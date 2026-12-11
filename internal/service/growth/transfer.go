package growth

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// TransferRules 是站内转账当前生效的规则。
type TransferRules struct {
	Open     bool         `json:"open"`
	Min      money.Amount `json:"min"`       // 单笔最小金额
	Max      money.Amount `json:"max"`       // 单笔最大金额，0 = 不限
	DayLimit money.Amount `json:"day_limit"` // 付款方单日累计上限，0 = 不限
	RateBP   money.BP     `json:"rate_bp"`   // 手续费率（付款方承担）
}

// Fee 计算一笔转账的手续费（四舍五入到分）。
func (r TransferRules) Fee(amount money.Amount) money.Amount {
	if r.RateBP <= 0 || amount <= 0 {
		return 0
	}
	return amount.MulBP(r.RateBP)
}

// TransferRules 读取站内转账规则。
func (s *Service) TransferRules(ctx context.Context) TransferRules {
	c := s.d.Conf
	return TransferRules{
		Open:     c.GetBool(ctx, sysconf.KeyInnerTransferOpen),
		Min:      c.GetAmount(ctx, sysconf.KeyInnerTransferMin),
		Max:      c.GetAmount(ctx, sysconf.KeyInnerTransferMax),
		DayLimit: c.GetAmount(ctx, sysconf.KeyInnerTransferDayLimit),
		RateBP:   c.GetBP(ctx, sysconf.KeyInnerTransferRateBP),
	}
}

// TransferDayUsed 返回商户今天（业务日）已转出的金额合计。
func (s *Service) TransferDayUsed(ctx context.Context, merchantID int64) (money.Amount, error) {
	return store.InnerTransferDaySum(ctx, s.d.Pool, merchantID, model.DateOf(s.now()))
}

// Payee 是转账前展示给付款方确认的收款方信息（全部遮挡）。
type Payee struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`    // 遮挡后的名称：实名姓名 / 企业名 > 结算户名；都没有时为空
	Account string `json:"account"` // 遮挡后的登录账号（邮箱或手机号）
}

// LookupPayee 按商户 ID、邮箱或手机号定位收款方。找不到、对方状态不正常都返回同一个 404，不区分原因。
func (s *Service) LookupPayee(ctx context.Context, fromID int64, account string) (*Payee, error) {
	if !s.TransferRules(ctx).Open {
		return nil, model.ErrFeatureClosed.WithMsg("站内转账暂未开放")
	}
	m, err := s.findPayee(ctx, strings.TrimSpace(account))
	if err != nil {
		return nil, err
	}
	if m.ID == fromID {
		return nil, model.Rejected("不能给自己转账")
	}
	return s.payeeOf(ctx, m), nil
}

func (s *Service) payeeOf(ctx context.Context, m *model.Merchant) *Payee {
	rn, err := store.RealnameApproved(ctx, s.d.Pool, m.ID)
	if err != nil {
		rn = nil // 只影响展示名称
	}
	return maskedPayee(m, rn)
}

// maskedPayee 组装遮挡后的商户名称：实名姓名 / 企业名 > 结算户名。
func maskedPayee(m *model.Merchant, rn *model.RealnameApplication) *Payee {
	p := &Payee{ID: m.ID, Name: MaskName(m.SettleName), Account: MaskAccount(m.Email, m.Phone)}
	if rn != nil {
		switch {
		case rn.Kind == model.RealnameCorp && rn.CorpName != "":
			p.Name = MaskName(rn.CorpName)
		case rn.Name != "":
			p.Name = MaskName(rn.Name)
		}
	}
	return p
}

// MaskedMerchants 批量返回一组商户的遮挡名称与账号（商户端展示转账对方、被邀请商户时用）。不存在的商户不在结果里。
func (s *Service) MaskedMerchants(ctx context.Context, ids []int64) (map[int64]*Payee, error) {
	ms, err := store.MerchantsByIDs(ctx, s.d.Pool, ids)
	if err != nil {
		return nil, err
	}
	rns, err := store.RealnameApprovedOf(ctx, s.d.Pool, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*model.RealnameApplication, len(rns))
	for i := range rns {
		byID[rns[i].MerchantID] = &rns[i]
	}
	out := make(map[int64]*Payee, len(ms))
	for i := range ms {
		out[ms[i].ID] = maskedPayee(&ms[i], byID[ms[i].ID])
	}
	return out, nil
}

var errPayeeNotFound = model.NotFound("收款商户不存在")

func (s *Service) findPayee(ctx context.Context, account string) (*model.Merchant, error) {
	if account == "" || len(account) > 128 {
		return nil, model.BadRequest("请输入收款方的商户 ID、邮箱或手机号")
	}
	var (
		m   *model.Merchant
		err error
	)
	switch {
	case strings.Contains(account, "@"):
		m, err = store.MerchantGetByEmail(ctx, s.d.Pool, account)
	case isDigits(account):
		err = store.ErrNotFound
		if len(account) == 11 && account[0] == '1' {
			m, err = store.MerchantGetByPhone(ctx, s.d.Pool, account)
		}
		if errors.Is(err, store.ErrNotFound) && len(account) <= 18 {
			id, _ := strconv.ParseInt(account, 10, 64)
			m, err = store.MerchantGet(ctx, s.d.Pool, id)
		}
	default:
		return nil, errPayeeNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, errPayeeNotFound
	}
	if err != nil {
		return nil, err
	}
	if m.Status != model.MerchantNormal {
		return nil, errPayeeNotFound
	}
	return m, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// TransferInput 是站内转账入参。FromID 必须来自会话。
type TransferInput struct {
	FromID    int64
	ToID      int64
	Amount    money.Amount // 收款方到账金额；手续费由付款方另付
	RequestID string       // 幂等键：同一付款方重复提交同一 request_id 只转一次
	Remark    string
	IP        string
}

// errTransferReplay 让事务回滚：(from_id, request_id) 已存在，改为返回已有转账。
var errTransferReplay = errors.New("growth: duplicate transfer request")

// Transfer 执行一笔站内转账。调用方（handler）应先完成登录密码的二次验证。
//
// 单个事务内：按商户 ID 升序锁定双方商户行（固定顺序，互转不会死锁）→ 按幂等键查重 → 校验规则与余额 →
// 写转账记录（唯一索引兜底）→ 付款方记「转出」「手续费」、收款方记「转入」。
//
// 幂等：同一付款方用同一 request_id 重复提交时，收款方与金额都一致则返回第一次的转账记录（replayed=true），
// 否则返回 409（CodeRequestReplay）。
func (s *Service) Transfer(ctx context.Context, in TransferInput) (t *model.InnerTransfer, replayed bool, err error) {
	rules := s.TransferRules(ctx)
	if !rules.Open {
		return nil, false, model.ErrFeatureClosed.WithMsg("站内转账暂未开放")
	}
	if err := checkRequestID(in.RequestID); err != nil {
		return nil, false, err
	}
	if in.Amount <= 0 || in.Amount > money.MaxAmount {
		return nil, false, model.BadRequest("转账金额不正确")
	}
	if in.ToID <= 0 {
		return nil, false, model.BadRequest("请选择收款商户")
	}
	if in.ToID == in.FromID {
		return nil, false, model.Rejected("不能给自己转账")
	}
	if in.Remark, err = cleanText("备注", in.Remark, maxRemarkLen); err != nil {
		return nil, false, err
	}

	// 幂等的快速路径（最终由事务内的查重与唯一索引兜底）
	if ex, err := store.InnerTransferGetByRequest(ctx, s.d.Pool, in.FromID, in.RequestID); err != nil {
		return nil, false, err
	} else if ex != nil {
		return replayTransfer(ex, &in)
	}

	for attempt := 0; ; attempt++ {
		no := s.d.IDGen.BizNo(ctx)
		err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
			var e error
			t, e = s.transferTx(ctx, tx, &in, rules, no)
			return e
		})
		if err == nil {
			break
		}
		if errors.Is(err, errTransferReplay) {
			ex, gerr := store.InnerTransferGetByRequest(ctx, s.d.Pool, in.FromID, in.RequestID)
			if gerr != nil {
				return nil, false, gerr
			}
			if ex == nil {
				return nil, false, model.Conflict("请求正在处理，请稍后查看转账记录")
			}
			return replayTransfer(ex, &in)
		}
		if db.IsUniqueViolation(err) && attempt < 2 { // 转账单号撞号：重新取号
			continue
		}
		return nil, false, err
	}
	s.audit(ctx, in.FromID, in.IP, ActionInnerTransfer, t.TransferNo,
		map[string]any{"to_id": t.ToID, "amount": t.Amount.String(), "fee": t.Fee.String()})
	return t, false, nil
}

func replayTransfer(ex *model.InnerTransfer, in *TransferInput) (*model.InnerTransfer, bool, error) {
	if ex.ToID != in.ToID || ex.Amount != in.Amount {
		return nil, false, model.ErrRequestReplay
	}
	return ex, true, nil
}

func (s *Service) transferTx(ctx context.Context, tx pgx.Tx, in *TransferInput, rules TransferRules, no string) (*model.InnerTransfer, error) {
	// 固定加锁顺序：商户 ID 小的先锁。A→B 与 B→A 并发时两个事务以相同顺序取锁，不会互相等待成环。
	first, second := in.FromID, in.ToID
	if first > second {
		first, second = second, first
	}
	locked := make(map[int64]*model.Merchant, 2)
	for _, id := range []int64{first, second} {
		m, err := store.MerchantGetForUpdate(ctx, tx, id)
		if errors.Is(err, store.ErrNotFound) {
			if id == in.ToID {
				return nil, errPayeeNotFound
			}
			return nil, model.NotFound("商户不存在")
		}
		if err != nil {
			return nil, err
		}
		locked[id] = m
	}
	from, to := locked[in.FromID], locked[in.ToID]

	// 已持有付款方行锁：同一付款方的转账在这里串行，查重与日累计都是准确的
	if ex, err := store.InnerTransferGetByRequest(ctx, tx, in.FromID, in.RequestID); err != nil {
		return nil, err
	} else if ex != nil {
		return nil, errTransferReplay
	}
	if from.Status != model.MerchantNormal {
		return nil, model.Rejected("当前账号状态不允许转账")
	}
	// 转出等同于资金离开本商户：被系统门禁（未实名 / 保证金未缴足）关掉结算的商户不能转出，否则可借道他人绕过限制
	if err := s.checkOutflowGate(ctx, tx, in.FromID); err != nil {
		return nil, err
	}
	// 管理员手动关闭了结算（settle_status=0，此时商户手动、自动结算都不可用）同样不能借转账把钱转走
	if from.SettleStatus != model.StatusOn {
		return nil, errSettleClosed
	}
	if to.Status != model.MerchantNormal {
		return nil, errPayeeNotFound
	}
	if rules.Min > 0 && in.Amount < rules.Min {
		return nil, model.ErrLimitExceeded.WithMsg("单笔最小转账金额为 %s 元", rules.Min)
	}
	if rules.Max > 0 && in.Amount > rules.Max {
		return nil, model.ErrLimitExceeded.WithMsg("单笔最大转账金额为 %s 元", rules.Max)
	}
	now := s.now()
	day := model.DateOf(now)
	if rules.DayLimit > 0 {
		used, err := store.InnerTransferDaySum(ctx, tx, in.FromID, day)
		if err != nil {
			return nil, err
		}
		if used+in.Amount > rules.DayLimit {
			left := max(rules.DayLimit-used, 0)
			return nil, model.ErrLimitExceeded.WithMsg("超出单日转账上限（今日还可转出 %s 元）", left)
		}
	}
	fee := rules.Fee(in.Amount)
	if from.Balance < in.Amount+fee {
		return nil, model.ErrInsufficientBalance.WithMsg("余额不足（需要 %s 元，含手续费 %s 元）", in.Amount+fee, fee)
	}

	t := &model.InnerTransfer{
		TransferNo: no, FromID: in.FromID, ToID: in.ToID, Amount: in.Amount, Fee: fee,
		RequestID: in.RequestID, Remark: in.Remark, ClientIP: in.IP, TradeDate: day, CreatedAt: now,
	}
	if err := store.InnerTransferInsert(ctx, tx, t); err != nil {
		if db.IsUniqueViolation(err) && db.ConstraintName(err) == "inner_transfers_request_uq" {
			return nil, errTransferReplay
		}
		return nil, err
	}
	// 一张凭证：借 转出方可用余额 金额+手续费 / 贷 转入方可用余额 金额 / 贷 代付与转账手续费收入 手续费
	// （双方商户行已在上面按 ID 顺序锁定）
	if _, err := s.d.Ledger.ChangeMany(ctx, tx, ledger.ChangeSet{
		BizType: model.BalInnerTransferOut, BizNo: no, MerchantID: in.FromID,
		Memo: "站内转账：商户 " + idStr(in.FromID) + " → 商户 " + idStr(in.ToID),
		Changes: []ledger.ChangeInput{
			{MerchantID: in.FromID, Direction: model.DirExpense, Amount: in.Amount, BizType: model.BalInnerTransferOut,
				TradeNo: no, Remark: "转账给商户 " + idStr(in.ToID)},
			{MerchantID: in.FromID, Direction: model.DirExpense, Amount: fee, BizType: model.BalInnerTransferFee,
				TradeNo: no, Remark: "站内转账手续费"},
			{MerchantID: in.ToID, Direction: model.DirIncome, Amount: in.Amount, BizType: model.BalInnerTransferIn,
				TradeNo: no, Remark: "来自商户 " + idStr(in.FromID) + " 的转账"},
		},
		Lines: []ledger.Line{ledger.Cr(model.AcctIncTransferFee, fee)},
	}); err != nil {
		return nil, err
	}
	return t, nil
}

// TransferOf 读取一笔转账，要求 merchantID 是付款方或收款方；否则与不存在一样返回 404。
func (s *Service) TransferOf(ctx context.Context, merchantID int64, transferNo string) (*model.InnerTransfer, error) {
	t, err := store.InnerTransferGet(ctx, s.d.Pool, transferNo)
	if err != nil {
		return nil, notFound(err, "转账记录不存在")
	}
	if merchantID != 0 && t.FromID != merchantID && t.ToID != merchantID {
		return nil, model.NotFound("转账记录不存在")
	}
	return t, nil
}
