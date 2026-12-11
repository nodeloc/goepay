package growth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 保证金的资金规则：
//
//   - 保证金是独立于 merchants.balance 的科目：余额在 merchant_deposits.balance，每次变动一行 deposit_records
//     （带前后余额）。它不在可用余额里，因此天然不能结算、代付、转账；
//   - 余额 → 保证金（订单收入划转、主动缴纳）：同一事务内 ledger 记一笔「划入保证金」支出 + 保证金流水一笔增加；
//   - 保证金 → 余额（后台退还、抵扣欠款）：同一事务内保证金流水一笔减少 + ledger 记一笔「保证金转回」收入；
//   - 扣罚：只有保证金流水一笔减少，钱归平台，不进任何商户余额；
//   - 加锁顺序固定为「商户行 → 保证金账户」。
//
// 应缴额度：后台可为单个商户设置；未单独设置的商户使用系统默认额度（deposit_default_required）。
// 订单收入划转：保证金未缴足时，平台代收的 API / 收款码订单（命中分账的除外）入账后，在同一事务内划转
// min(缺口, 商户实收 × 划转比例, 当前可用余额)；余额为负或不足时少划或不划，绝不会让入账失败。
// 退款：不自动动用保证金——商户发起的退款余额不足照旧拒绝；后台强制退款把余额扣成负数后，
// 可用「抵扣欠款」把保证金转入余额补到 0（不下调应缴额度，之后的订单收入会继续补足保证金）。

// DepositView 是商户的保证金状态。
type DepositView struct {
	Open      bool         `json:"open"`      // 系统是否启用保证金
	Required  money.Amount `json:"required"`  // 应缴额度
	Custom    bool         `json:"custom"`    // 应缴额度是否为该商户单独设置（false = 系统默认）
	Balance   money.Amount `json:"balance"`   // 已缴金额
	Shortfall money.Amount `json:"shortfall"` // 还需缴纳 = max(应缴 − 已缴, 0)
	RateBP    money.BP     `json:"rate_bp"`   // 订单收入划转比例
}

func (s *Service) depositOpen(ctx context.Context) bool {
	return s.d.Conf.GetBool(ctx, sysconf.KeyDepositOpen)
}

func (s *Service) depositView(ctx context.Context, d *model.MerchantDeposit) *DepositView {
	v := &DepositView{
		Open:     s.depositOpen(ctx),
		Required: s.d.Conf.GetAmount(ctx, sysconf.KeyDepositDefaultRequired),
		RateBP:   s.d.Conf.GetBP(ctx, sysconf.KeyDepositOrderRateBP),
	}
	if d != nil {
		v.Balance = d.Balance
		if d.Required != nil {
			v.Required, v.Custom = *d.Required, true
		}
	}
	v.Shortfall = max(v.Required-v.Balance, 0)
	return v
}

// Deposit 返回商户的保证金状态。
func (s *Service) Deposit(ctx context.Context, merchantID int64) (*DepositView, error) {
	d, err := store.DepositGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, err
	}
	return s.depositView(ctx, d), nil
}

// DepositViewOf 把一个保证金账户换算成展示用的状态（后台列表用）。
func (s *Service) DepositViewOf(ctx context.Context, d *model.MerchantDeposit) *DepositView {
	return s.depositView(ctx, d)
}

// changeDeposit 在事务内变更保证金余额并写流水。acct 必须是本事务内用 DepositGetForUpdate 取得的。
func (s *Service) changeDeposit(ctx context.Context, tx pgx.Tx, acct *model.MerchantDeposit, r *model.DepositRecord) error {
	if r.Amount <= 0 {
		return errors.New("growth: 保证金变更金额必须大于 0")
	}
	before := acct.Balance
	after := before + r.Amount
	if r.Direction == model.DirExpense {
		after = before - r.Amount
	}
	if after < 0 {
		return model.Rejected("保证金余额不足（当前 %s 元）", before)
	}
	ok, err := store.DepositSetBalance(ctx, tx, acct.MerchantID, before, after)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("growth: 商户 %d 的保证金余额在锁定期间被改动", acct.MerchantID)
	}
	r.MerchantID, r.BalanceBefore, r.BalanceAfter, r.CreatedAt = acct.MerchantID, before, after, s.now()
	if err := store.DepositRecordInsert(ctx, tx, r); err != nil {
		return err
	}
	acct.Balance = after
	return nil
}

// depositHold 是入账事务内的保证金划转（见本文件开头的规则）。
func (s *Service) depositHold(ctx context.Context, tx pgx.Tx, o *model.Order) error {
	if !s.depositOpen(ctx) {
		return nil
	}
	rate := s.d.Conf.GetBP(ctx, sysconf.KeyDepositOrderRateBP)
	if rate <= 0 || o.MerchantAmount <= 0 || o.ChannelMode != model.ChannelModePlatform ||
		(o.BizType != model.BizAPI && o.BizType != model.BizQRCode) || profitShared(o) {
		return nil
	}
	def := s.d.Conf.GetAmount(ctx, sysconf.KeyDepositDefaultRequired)
	// 不加锁的预判：绝大多数订单（不需要保证金或已缴足）到这里就结束，只多一次主键查询
	d, err := store.DepositGet(ctx, tx, o.MerchantID)
	if err != nil {
		return err
	}
	if shortfallOf(d, def) <= 0 {
		return nil
	}
	// 商户行已被本事务的入账记账锁定；这里再取一次是为了读到入账后的余额
	m, err := store.MerchantGetForUpdate(ctx, tx, o.MerchantID)
	if err != nil {
		return err
	}
	acct, err := store.DepositGetForUpdate(ctx, tx, o.MerchantID)
	if err != nil {
		return err
	}
	take := min(shortfallOf(acct, def), o.MerchantAmount.MulBP(rate), max(m.Balance, 0))
	if take <= 0 {
		return nil
	}
	if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
		MerchantID: o.MerchantID, Direction: model.DirExpense, Amount: take, BizType: model.BalDepositIn,
		TradeNo: o.TradeNo, Remark: "订单收入划入保证金",
	}); err != nil {
		return err
	}
	return s.changeDeposit(ctx, tx, acct, &model.DepositRecord{
		Direction: model.DirIncome, Amount: take, BizType: model.DepOrderHold, TradeNo: o.TradeNo,
		Remark: "订单收入按 " + rate.String() + "% 划入", Operator: "system",
	})
}

// profitShared 判断订单是否命中了分账（orders.ext 里有 profit_sharing 标记）。分账订单的收入随后要分给接收方，
// 不从中划转保证金，免得分账时余额不足。
func profitShared(o *model.Order) bool {
	if len(o.Ext) == 0 || !bytes.Contains(o.Ext, []byte(`"profit_sharing"`)) {
		return false
	}
	var ext map[string]json.RawMessage
	if json.Unmarshal(o.Ext, &ext) != nil {
		return false
	}
	v, ok := ext["profit_sharing"]
	return ok && string(v) != "null" && string(v) != "false"
}

func shortfallOf(d *model.MerchantDeposit, def money.Amount) money.Amount {
	req, bal := def, money.Amount(0)
	if d != nil {
		bal = d.Balance
		if d.Required != nil {
			req = *d.Required
		}
	}
	return req - bal
}

// DepositPayInput 是商户主动缴纳保证金的入参。MerchantID 必须来自会话。
type DepositPayInput struct {
	MerchantID int64
	Amount     money.Amount
	RequestID  string // 幂等键
	IP         string
}

var errDepositReplay = errors.New("growth: duplicate deposit request")

// PayDeposit 商户从余额主动缴纳保证金：金额不能超过缺口。调用方应先完成登录密码的二次验证。
// 幂等：同一商户重复提交同一 request_id，金额一致则返回第一次的流水，否则 409。
func (s *Service) PayDeposit(ctx context.Context, in DepositPayInput) (rec *model.DepositRecord, replayed bool, err error) {
	if !s.depositOpen(ctx) {
		return nil, false, model.ErrFeatureClosed.WithMsg("保证金功能暂未开放")
	}
	if err := checkRequestID(in.RequestID); err != nil {
		return nil, false, err
	}
	if in.Amount <= 0 || in.Amount > money.MaxAmount {
		return nil, false, model.BadRequest("缴纳金额不正确")
	}
	replay := func(ex *model.DepositRecord) (*model.DepositRecord, bool, error) {
		if ex.BizType != model.DepPayIn || ex.Amount != in.Amount {
			return nil, false, model.ErrRequestReplay
		}
		return ex, true, nil
	}
	if ex, err := store.DepositRecordGetByRequest(ctx, s.d.Pool, in.MerchantID, in.RequestID); err != nil {
		return nil, false, err
	} else if ex != nil {
		return replay(ex)
	}
	def := s.d.Conf.GetAmount(ctx, sysconf.KeyDepositDefaultRequired)
	no := s.d.IDGen.BizNo(ctx)
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		m, err := store.MerchantGetForUpdate(ctx, tx, in.MerchantID)
		if err != nil {
			return notFound(err, "商户不存在")
		}
		if ex, err := store.DepositRecordGetByRequest(ctx, tx, in.MerchantID, in.RequestID); err != nil {
			return err
		} else if ex != nil {
			return errDepositReplay
		}
		acct, err := store.DepositGetForUpdate(ctx, tx, in.MerchantID)
		if err != nil {
			return err
		}
		short := shortfallOf(acct, def)
		if short <= 0 {
			return model.Rejected("保证金已缴足，无需再缴纳")
		}
		if in.Amount > short {
			return model.Rejected("最多还需缴纳 %s 元", short)
		}
		if m.Balance < in.Amount {
			return model.ErrInsufficientBalance.WithMsg("余额不足")
		}
		if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
			MerchantID: in.MerchantID, Direction: model.DirExpense, Amount: in.Amount, BizType: model.BalDepositIn,
			TradeNo: no, Remark: "主动缴纳保证金",
		}); err != nil {
			return err
		}
		r := &model.DepositRecord{
			Direction: model.DirIncome, Amount: in.Amount, BizType: model.DepPayIn, TradeNo: no,
			RequestID: in.RequestID, Remark: "从余额缴纳", Operator: "merchant",
		}
		if err := s.changeDeposit(ctx, tx, acct, r); err != nil {
			if db.IsUniqueViolation(err) {
				return errDepositReplay
			}
			return err
		}
		rec = r
		return nil
	})
	if errors.Is(err, errDepositReplay) {
		ex, gerr := store.DepositRecordGetByRequest(ctx, s.d.Pool, in.MerchantID, in.RequestID)
		if gerr != nil {
			return nil, false, gerr
		}
		if ex == nil {
			return nil, false, model.Conflict("请求正在处理，请稍后查看保证金记录")
		}
		return replay(ex)
	}
	if err != nil {
		return nil, false, err
	}
	s.audit(ctx, in.MerchantID, in.IP, ActionDepositPay, rec.TradeNo, map[string]any{"amount": rec.Amount.String()})
	s.reconcileAfter(ctx, in.MerchantID)
	return rec, false, nil
}

// ---------------------------------------------------------------- 后台

// SetDepositRequired 由后台设置商户的应缴保证金额度；required 为 nil 表示恢复为系统默认额度。
func (s *Service) SetDepositRequired(ctx context.Context, merchantID int64, required *money.Amount) (*DepositView, error) {
	if _, err := store.MerchantGet(ctx, s.d.Pool, merchantID); err != nil {
		return nil, notFound(err, "商户不存在")
	}
	if required != nil && (*required < 0 || *required > money.MaxAmount) {
		return nil, model.BadRequest("应缴额度不正确")
	}
	if err := store.DepositSetRequired(ctx, s.d.Pool, merchantID, required); err != nil {
		return nil, err
	}
	s.reconcileAfter(ctx, merchantID)
	return s.Deposit(ctx, merchantID)
}

// 后台保证金操作类型。
const (
	DepositOpRefund  = "refund"  // 退还到商户余额（默认同时把应缴额度下调到剩余的已缴金额）
	DepositOpOffset  = "offset"  // 抵扣欠款：仅当商户余额为负时，把保证金转入余额，最多补到 0
	DepositOpPenalty = "penalty" // 扣罚：从保证金中扣除，归平台
)

// DepositOpInput 是后台保证金操作的入参。
type DepositOpInput struct {
	MerchantID   int64
	Op           string       // DepositOpRefund / DepositOpOffset / DepositOpPenalty
	Amount       money.Amount // 退还、扣罚必填；抵扣为 0 时表示「能抵多少抵多少」
	Reason       string       // 必填
	Operator     string       // 管理员用户名
	KeepRequired bool         // 仅退还：true 时不下调应缴额度（之后的订单收入会重新补足）
	RequestID    string       // 可选的幂等键
}

// DepositOp 执行后台的保证金退还 / 抵扣欠款 / 扣罚。原因必填；审计日志由调用方（handler）写。
func (s *Service) DepositOp(ctx context.Context, in DepositOpInput) (rec *model.DepositRecord, err error) {
	biz := map[string]string{DepositOpRefund: model.DepRefund, DepositOpOffset: model.DepOffset, DepositOpPenalty: model.DepPenalty}[in.Op]
	if biz == "" {
		return nil, model.BadRequest("不支持的保证金操作")
	}
	if in.Reason, err = cleanText("原因", in.Reason, maxReasonLen); err != nil {
		return nil, err
	}
	if in.Reason == "" {
		return nil, model.BadRequest("请填写原因")
	}
	if in.RequestID != "" {
		if err := checkRequestID(in.RequestID); err != nil {
			return nil, err
		}
	}
	if in.Amount < 0 || in.Amount > money.MaxAmount || (in.Amount == 0 && in.Op != DepositOpOffset) {
		return nil, model.BadRequest("金额不正确")
	}
	no := s.d.IDGen.BizNo(ctx)
	var replay *model.DepositRecord
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		m, err := store.MerchantGetForUpdate(ctx, tx, in.MerchantID)
		if err != nil {
			return notFound(err, "商户不存在")
		}
		if ex, err := store.DepositRecordGetByRequest(ctx, tx, in.MerchantID, in.RequestID); err != nil {
			return err
		} else if ex != nil {
			replay = ex
			return nil
		}
		acct, err := store.DepositGetForUpdate(ctx, tx, in.MerchantID)
		if err != nil {
			return err
		}
		amount := in.Amount
		if in.Op == DepositOpOffset {
			if m.Balance >= 0 {
				return model.Rejected("商户余额没有欠款，无需抵扣")
			}
			most := min(-m.Balance, acct.Balance)
			if amount == 0 {
				amount = most
			}
			if amount > most {
				return model.Rejected("最多可抵扣 %s 元", most)
			}
		}
		if amount <= 0 || amount > acct.Balance {
			return model.Rejected("保证金余额不足（当前 %s 元）", acct.Balance)
		}
		r := &model.DepositRecord{
			Direction: model.DirExpense, Amount: amount, BizType: biz, TradeNo: no,
			RequestID: in.RequestID, Remark: in.Reason, Operator: in.Operator,
		}
		if err := s.changeDeposit(ctx, tx, acct, r); err != nil {
			return err
		}
		if in.Op != DepositOpPenalty {
			// 借 商户保证金 / 贷 商户可用余额（默认对方科目）
			if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
				MerchantID: in.MerchantID, Direction: model.DirIncome, Amount: amount, BizType: model.BalDepositOut,
				TradeNo: no, Remark: model.DepositBizName(biz) + "：" + in.Reason,
			}); err != nil {
				return err
			}
		} else if _, err := s.d.Ledger.Post(ctx, tx, ledger.Entry{
			// 扣罚归平台：借 商户保证金 / 贷 保证金罚没收入
			BizType: model.JournalDepositFine, BizNo: no, MerchantID: in.MerchantID, Memo: "保证金扣罚：" + in.Reason,
			Lines: []ledger.Line{ledger.Dr(ledger.Deposit(in.MerchantID), amount), ledger.Cr(model.AcctIncPenalty, amount)},
		}); err != nil {
			return err
		}
		if in.Op == DepositOpRefund && !in.KeepRequired {
			// 退还后把应缴额度下调到剩余的已缴金额，否则后续订单收入又会被划回保证金
			left := acct.Balance
			if err := store.DepositSetRequired(ctx, tx, in.MerchantID, &left); err != nil {
				return err
			}
		}
		rec = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	if replay != nil {
		if replay.BizType != biz || (in.Amount != 0 && replay.Amount != in.Amount) {
			return nil, model.ErrRequestReplay
		}
		return replay, nil
	}
	s.reconcileAfter(ctx, in.MerchantID)
	return rec, nil
}

// VerifyDeposit 校验某商户保证金账本的自洽性：流水按 id 首尾相接、每行前后余额与方向 / 金额一致、
// 最后一行等于账户当前余额；并与余额账本交叉核对两边之间的划转合计。用于对账与测试，不要在请求路径上调用。
func (s *Service) VerifyDeposit(ctx context.Context, q db.Querier, merchantID int64) error {
	acct, err := store.DepositGet(ctx, q, merchantID)
	if err != nil {
		return err
	}
	recs, err := store.DepositRecordsOfMerchant(ctx, q, merchantID)
	if err != nil {
		return err
	}
	var prev money.Amount
	for i, r := range recs {
		if r.BalanceBefore != prev {
			return fmt.Errorf("growth: 商户 %d 第 %d 条保证金流水(id=%d) 的变更前余额 %s 与上一条的变更后余额 %s 不衔接",
				merchantID, i+1, r.ID, r.BalanceBefore, prev)
		}
		want := r.BalanceBefore + r.Amount
		if r.Direction == model.DirExpense {
			want = r.BalanceBefore - r.Amount
		}
		if r.BalanceAfter != want || want < 0 {
			return fmt.Errorf("growth: 商户 %d 保证金流水(id=%d) 前后余额与金额不符", merchantID, r.ID)
		}
		prev = r.BalanceAfter
	}
	var cur money.Amount
	if acct != nil {
		cur = acct.Balance
	}
	if cur != prev {
		return fmt.Errorf("growth: 商户 %d 当前保证金 %s 与流水推算的 %s 不一致", merchantID, cur, prev)
	}
	// 跨账核对：余额一侧的「划入保证金 / 保证金转回」必须与保证金一侧来自 / 回到余额的变动逐项相等
	x, err := store.DepositCross(ctx, q, merchantID)
	if err != nil {
		return err
	}
	if x.BalanceIn != x.DepositIn || x.BalanceOut != x.DepositOut {
		return fmt.Errorf("growth: 商户 %d 余额与保证金之间的划转不一致：余额划入 %s / 保证金收到 %s，保证金转回 %s / 余额收到 %s",
			merchantID, x.BalanceIn, x.DepositIn, x.DepositOut, x.BalanceOut)
	}
	return nil
}
