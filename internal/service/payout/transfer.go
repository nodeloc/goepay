package payout

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/fanout"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// upstreamTimeout 是单次代付 / 查询上游调用的总时限。
const upstreamTimeout = 30 * time.Second

// TransferInput 是代付入参。
type TransferInput struct {
	MerchantID int64        // 0 = 平台发起（后台操作，不扣商户余额）
	OutBizNo   string       // 商户转账单号（幂等键）；平台发起可空
	PayType    string       // alipay / wxpay / bank
	ChannelID  int64        // 0 = 按 PayType 自动选择支持代付的通道
	Account    string       // 收款账号
	Name       string       // 收款人姓名（可空）
	Amount     money.Amount //
	Remark     string
	Source     int16 // model.TransferSourceXxx
}

func (in *TransferInput) normalize() error {
	in.OutBizNo = strings.TrimSpace(in.OutBizNo)
	in.PayType = strings.TrimSpace(in.PayType)
	in.Account = strings.TrimSpace(in.Account)
	in.Name = strings.TrimSpace(in.Name)
	in.Remark = strings.TrimSpace(in.Remark)
	switch {
	case in.MerchantID < 0:
		return model.BadRequest("商户号不正确")
	case !ValidTransferType(in.PayType):
		return model.BadRequest("不支持的代付方式")
	case in.Account == "":
		return model.BadRequest("收款账号不能为空")
	case utf8.RuneCountInString(in.Account) > 128:
		return model.BadRequest("收款账号过长")
	case utf8.RuneCountInString(in.Name) > 64:
		return model.BadRequest("收款人姓名过长")
	case utf8.RuneCountInString(in.Remark) > 200:
		return model.BadRequest("备注过长")
	case len(in.OutBizNo) > 64:
		return model.BadRequest("商户转账单号过长")
	case in.Amount <= 0:
		return model.BadRequest("转账金额必须大于 0")
	case in.Amount > money.MaxAmount:
		return model.BadRequest("转账金额超出范围")
	case in.Source < model.TransferSourceAPI || in.Source > model.TransferSourceSettle:
		return model.BadRequest("代付来源无效")
	}
	return nil
}

// TransferFee 返回商户发起一笔 amount 的代付需要支付的手续费（系统设置 + 商户组覆盖）。
func (s *Service) TransferFee(ctx context.Context, merchantID int64, amount money.Amount) (money.Amount, error) {
	m, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		return 0, bizNotFound(err, "商户不存在")
	}
	return s.transferFee(ctx, m.GroupID, amount), nil
}

func (s *Service) transferFee(ctx context.Context, groupID int64, amount money.Amount) money.Amount {
	rate := s.d.Conf.GetBP(ctx, sysconf.KeyTransferRateBP)
	min := s.d.Conf.GetAmount(ctx, sysconf.KeyTransferFeeMin)
	gs := s.groupSettings(ctx, s.d.Pool, groupID)
	if gs.TransferRateBP != nil {
		rate = *gs.TransferRateBP
	}
	if gs.TransferFeeMin != nil {
		min = *gs.TransferFeeMin
	}
	return calcFee(amount, rate, min, 0)
}

// checkMerchantTransfer 校验商户是否可以发起这笔代付，返回手续费。
func (s *Service) checkMerchantTransfer(ctx context.Context, in *TransferInput) (money.Amount, error) {
	m, err := store.MerchantGet(ctx, s.d.Pool, in.MerchantID)
	if err != nil {
		return 0, bizNotFound(err, "商户不存在")
	}
	conf := s.d.Conf
	switch {
	case !conf.GetBool(ctx, sysconf.KeyTransferOpen):
		return 0, model.Rejected("平台未开放代付功能")
	case m.Status != model.MerchantNormal:
		return 0, model.Rejected("商户状态异常，无法代付")
	case !m.TransferEnabled:
		return 0, model.Rejected("该商户未开通代付功能")
	}
	if err := s.checkOutflow(ctx, m, in.Source); err != nil {
		return 0, err
	}
	if min := conf.GetAmount(ctx, sysconf.KeyTransferMinAmount); in.Amount < min {
		return 0, model.Rejected("单笔代付金额不能低于 %s 元", min)
	}
	if max := conf.GetAmount(ctx, sysconf.KeyTransferMaxAmount); max > 0 && in.Amount > max {
		return 0, model.Rejected("单笔代付金额不能超过 %s 元", max)
	}
	return s.transferFee(ctx, m.GroupID, in.Amount), nil
}

// errSettleClosed 与站内转账的文案一致（growth 包）。
var errSettleClosed = model.Rejected("该商户的结算功能已关闭，暂不能转出资金")

// checkOutflow 检查商户自己发起的代付（API / 商户后台）能否把钱转出本商户。
//
// 代付与结算、站内转账一样是「余额离开本商户」：管理员关闭了商户的结算（settle_status=0，通常是风控处置），
// 或商户被系统门禁限制（未实名 / 保证金未缴足）时，结算与站内转账都会被拒绝，代付也必须一样，
// 否则开通了代付的商户可以绕过这些限制把余额付出去。每次发起都直接读库判断（m 是刚读出的商户行，
// 门禁按当前规则实时计算），不依赖缓存或后台对账任务的进度。
//
// 管理后台代商户发起的代付（TransferSourceAdmin）是平台自己的决定，不受此限制；结算打款不经过这里（MerchantID 为 0）。
func (s *Service) checkOutflow(ctx context.Context, m *model.Merchant, source int16) error {
	if source != model.TransferSourceAPI && source != model.TransferSourceMerchant {
		return nil
	}
	if m.SettleStatus != model.StatusOn {
		return errSettleClosed
	}
	if s.d.OutflowGate != nil {
		return s.d.OutflowGate(ctx, s.d.Pool, m.ID)
	}
	return nil
}

// sameRequest 判断重复提交的请求是否与已有代付单一致（幂等重放时防止「同号不同单」）。
func sameRequest(t *model.Transfer, in *TransferInput) bool {
	return t.Amount == in.Amount && t.Account == in.Account && t.PayType == in.PayType
}

func (s *Service) replay(t *model.Transfer, in *TransferInput) (*model.Transfer, error) {
	if !sameRequest(t, in) {
		return nil, model.Conflict("商户转账单号已存在，且金额或收款账号与原请求不一致")
	}
	return t, nil
}

// errDuplicate 表示并发的重复提交已先一步写入同一个 (merchant_id, out_biz_no)。
var errDuplicate = errors.New("payout: duplicate out_biz_no")

// CreateTransfer 发起代付：商户发起时先扣余额（金额 + 手续费），上游明确失败则退回；结果未知保持处理中，由定时任务收敛。
//
// 幂等：OutBizNo 非空时以 (MerchantID, OutBizNo) 为幂等键——重复提交直接返回已有代付单（不再扣款、不再请求上游）；
// 同号但金额 / 收款账号 / 代付方式不同返回 409。
//
// 返回值：成功受理时返回代付单，其 Status 可能是成功、处理中或失败（上游明确拒绝，余额已退回，原因在 Result）；
// 参数或业务校验不通过（未开通代付、余额不足 model.ErrInsufficientBalance、没有可用通道等）返回 error，此时没有生成代付单。
func (s *Service) CreateTransfer(ctx context.Context, in TransferInput) (*model.Transfer, error) {
	return s.createTransfer(ctx, in, nil)
}

// createTransfer 是 CreateTransfer 的实现；hook 在「写入代付单并扣款」的事务内执行（结算打款用它关联结算单）。
func (s *Service) createTransfer(ctx context.Context, in TransferInput, hook func(context.Context, pgx.Tx, *model.Transfer) error) (*model.Transfer, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	var fee money.Amount
	if in.MerchantID > 0 {
		f, err := s.checkMerchantTransfer(ctx, &in)
		if err != nil {
			return nil, err
		}
		fee = f
	}
	if in.OutBizNo != "" {
		if t, err := store.TransferGetByOutBizNo(ctx, s.d.Pool, in.MerchantID, in.OutBizNo); err == nil {
			return s.replay(t, &in)
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	l, tr, err := s.pickChannel(ctx, in.PayType, in.ChannelID)
	if err != nil {
		return nil, err
	}

	var cost money.Amount
	if in.MerchantID > 0 {
		cost = in.Amount + fee
	}
	var t *model.Transfer
	for attempt := 0; ; attempt++ {
		t = &model.Transfer{
			BizNo: s.d.IDGen.BizNo(ctx), OutBizNo: in.OutBizNo, MerchantID: in.MerchantID,
			PayType: in.PayType, ChannelID: l.Model.ID, Account: in.Account, Name: in.Name,
			Amount: in.Amount, CostAmount: cost, Status: model.TransferProcessing,
			Source: in.Source, Remark: in.Remark, CreatedAt: s.d.Now(),
		}
		err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
			// 先插入代付单：唯一索引在扣款之前挡住并发的重复提交
			if err := store.TransferInsert(ctx, tx, t); err != nil {
				if db.IsUniqueViolation(err) && db.ConstraintName(err) == "transfers_merchant_out_uq" {
					return errDuplicate
				}
				return err
			}
			if cost > 0 {
				if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
					MerchantID: in.MerchantID, Direction: model.DirExpense, Amount: cost,
					BizType: model.BalTransfer, TradeNo: t.BizNo, Remark: transferRemark(in.Amount, fee),
				}); err != nil {
					return err
				}
			}
			if hook != nil {
				return hook(ctx, tx, t)
			}
			return nil
		})
		if err != nil && db.IsUniqueViolation(err) && attempt < 2 {
			continue // 单号碰撞（Redis 序列不可用时的随机降级）：重新取号
		}
		break
	}
	if errors.Is(err, errDuplicate) {
		exist, gerr := store.TransferGetByOutBizNo(ctx, s.d.Pool, in.MerchantID, in.OutBizNo)
		if gerr != nil {
			return nil, gerr
		}
		return s.replay(exist, &in)
	}
	if err != nil {
		return nil, err
	}

	// 请求上游。客户端断开不应打断已经开始的上游调用，否则本可明确的结果会变成「未知」。
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upstreamTimeout)
	defer cancel()
	res, uerr := tr.Transfer(uctx, s.transferRequest(l, t))
	return s.settleOutcome(uctx, t.BizNo, res, uerr, false)
}

func transferRemark(amount, fee money.Amount) string {
	if fee > 0 {
		return fmt.Sprintf("代付 %s 元，手续费 %s 元", amount, fee)
	}
	return "代付 " + amount.String() + " 元"
}

func (s *Service) transferRequest(l *loaded, t *model.Transfer) *channel.TransferRequest {
	return &channel.TransferRequest{
		Channel: l.Chan, BizNo: t.BizNo, Type: t.PayType, Account: t.Account, Name: t.Name, Amount: t.Amount, Remark: t.Remark,
	}
}

// settleOutcome 按三态约定处理一次上游调用（Transfer 或 TransferQuery）的结果，并返回最新的代付单。
//
//   - (res, nil)：上游明确答复——成功 / 失败走终态迁移，处理中只补记上游单号与收款确认凭据；
//   - (nil, *channel.Error)：发起代付时表示请求未发出，按失败处理（退回余额）；查询时只说明「查询未成功」，保持处理中；
//   - (nil, 其它 error)：结果未知，保持处理中，由后续查询收敛。
func (s *Service) settleOutcome(ctx context.Context, bizNo string, res *channel.TransferResult, uerr error, isQuery bool) (*model.Transfer, error) {
	var (
		ce       *channel.Error
		queryErr error
	)
	switch {
	case uerr == nil && res != nil:
		switch res.Status {
		case channel.StatusSuccess:
			paidAt := res.PaidAt
			if paidAt.IsZero() {
				paidAt = s.d.Now()
			}
			if err := s.finish(ctx, bizNo, true, res.APIOrderNo, res.Msg, paidAt); err != nil {
				return nil, err
			}
		case channel.StatusFailed:
			msg := res.Msg
			if msg == "" {
				msg = "上游返回代付失败"
			}
			if err := s.finish(ctx, bizNo, false, res.APIOrderNo, msg, time.Time{}); err != nil {
				return nil, err
			}
		default:
			f := store.Fields{}
			if res.APIOrderNo != "" {
				f["api_order_no"] = res.APIOrderNo
			}
			if res.Msg != "" {
				f["result"] = truncate(res.Msg, 500)
			}
			if res.Package != "" {
				// 需要收款人确认的转账：凭据要交给收款人拉起确认页，丢了这笔钱就没法收（查询也未必再返回）
				f["confirm_package"] = res.Package
			}
			if len(f) > 0 {
				if _, err := store.TransferUpdateProcessing(ctx, s.d.Pool, bizNo, f); err != nil {
					s.d.Logger.WarnContext(ctx, "payout: 记录上游代付单号 / 确认凭据失败", "biz_no", bizNo, "err", err)
				}
			}
		}
	case uerr == nil:
		// 插件既没有结果也没有错误：按未知处理
		s.d.Logger.WarnContext(ctx, "payout: 通道未返回代付结果，保持处理中", "biz_no", bizNo)
	case errors.As(uerr, &ce) || errors.Is(uerr, channel.ErrNotSupported):
		msg := "通道不支持该代付方式"
		if ce != nil {
			msg = ce.Msg
		}
		if isQuery {
			queryErr = model.Rejected("查询代付结果失败：%s", msg)
		} else if err := s.finish(ctx, bizNo, false, "", msg, time.Time{}); err != nil {
			return nil, err
		}
	default:
		s.d.Logger.WarnContext(ctx, "payout: 代付结果未知，保持处理中等待查询", "biz_no", bizNo, "query", isQuery, "err", uerr)
		if isQuery {
			queryErr = model.Rejected("暂时无法从上游查询代付结果，请稍后再试")
		} else if _, err := store.TransferUpdateProcessing(ctx, s.d.Pool, bizNo, store.Fields{"result": "结果未知，等待向上游查询确认"}); err != nil {
			s.d.Logger.WarnContext(ctx, "payout: 更新代付单备注失败", "biz_no", bizNo, "err", err)
		}
	}
	t, err := store.TransferGet(ctx, s.d.Pool, bizNo)
	if err != nil {
		return nil, err
	}
	return t, queryErr
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// finish 把处理中的代付单迁移到终态（唯一入口）。事务内锁代付单行，「处理中」闸门保证只生效一次：
// 失败时把商户发起的扣款（金额 + 手续费）原额退回；结算打款的代付单同时回写结算单（成功 → 已完成，失败 → 退回待结算）。
// 代付单已是终态时什么都不做。
func (s *Service) finish(ctx context.Context, bizNo string, success bool, apiOrderNo, msg string, paidAt time.Time) error {
	return db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		t, err := store.TransferGetForUpdate(ctx, tx, bizNo)
		if err != nil {
			return bizNotFound(err, "代付单不存在")
		}
		if t.Status != model.TransferProcessing {
			return nil
		}
		now := s.d.Now()
		if success {
			hit, err := store.TransferMarkSuccess(ctx, tx, bizNo, apiOrderNo, msg, paidAt)
			if err != nil || !hit {
				return err
			}
			if err := s.postTransferDone(ctx, tx, t); err != nil {
				return err
			}
		} else {
			hit, err := store.TransferMarkFailed(ctx, tx, bizNo, msg)
			if err != nil || !hit {
				return err
			}
			if apiOrderNo != "" {
				if _, err := store.TransferUpdate(ctx, tx, bizNo, store.Fields{"api_order_no": apiOrderNo}); err != nil {
					return err
				}
			}
			if t.MerchantID > 0 && t.CostAmount > 0 {
				if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
					MerchantID: t.MerchantID, Direction: model.DirIncome, Amount: t.CostAmount,
					BizType: model.BalTransferReturn, TradeNo: t.BizNo, Remark: "代付失败退回",
				}); err != nil {
					return err
				}
			}
		}
		if t.Source != model.TransferSourceSettle {
			return nil
		}
		st, err := store.SettlementGetByTransferNo(ctx, tx, bizNo)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		from := []int16{model.SettleProcessing}
		if success {
			hit, err := store.SettlementMark(ctx, tx, st.ID, from, model.SettleDone, "打款成功", &now)
			if err != nil || !hit {
				return err
			}
			return s.postSettleDone(ctx, tx, st, t.ChannelID) // 借 结算在途 / 贷 代付通道待清算、结算手续费收入
		}
		_, err = store.SettlementMark(ctx, tx, st.ID, from, model.SettlePending, "打款失败："+msg, nil)
		return err
	})
}

// GetTransfer 按平台单号查询代付单（不访问上游）。merchantID 非 0 时要求代付单属于该商户，否则返回 404。
func (s *Service) GetTransfer(ctx context.Context, merchantID int64, bizNo string) (*model.Transfer, error) {
	t, err := store.TransferGet(ctx, s.d.Pool, bizNo)
	if err != nil {
		return nil, bizNotFound(err, "代付单不存在")
	}
	if merchantID != 0 && t.MerchantID != merchantID {
		return nil, model.NotFound("代付单不存在")
	}
	return t, nil
}

// QueryTransfer 查询代付单（bizNo 与 outBizNo 二选一）；处理中的会向上游查询一次并收敛状态。merchantID 为 0 表示不限。
// 按 outBizNo 查询必须同时提供 merchantID。上游查询失败时仍返回当前的代付单（保持处理中），不报错。
func (s *Service) QueryTransfer(ctx context.Context, merchantID int64, bizNo, outBizNo string) (*model.Transfer, error) {
	var (
		t   *model.Transfer
		err error
	)
	switch {
	case bizNo != "":
		t, err = s.GetTransfer(ctx, merchantID, bizNo)
	case outBizNo != "" && merchantID != 0:
		t, err = store.TransferGetByOutBizNo(ctx, s.d.Pool, merchantID, outBizNo)
		err = bizNotFound(err, "代付单不存在")
	default:
		return nil, model.BadRequest("请提供转账单号")
	}
	if err != nil {
		return nil, err
	}
	if t.Status != model.TransferProcessing {
		return t, nil
	}
	latest, serr := s.SyncTransfer(ctx, t.BizNo)
	if latest != nil {
		return latest, nil
	}
	if serr != nil {
		s.d.Logger.WarnContext(ctx, "payout: 查询代付单时同步上游失败", "biz_no", t.BizNo, "err", serr)
	}
	return t, nil
}

// SyncTransfer 向上游查询一笔处理中的代付并收敛状态（transfer_query 任务与后台「同步状态」共用）。
// 返回最新的代付单；已是终态的直接返回。上游查询不成功时同时返回代付单（仍为处理中）与可展示的错误。
func (s *Service) SyncTransfer(ctx context.Context, bizNo string) (*model.Transfer, error) {
	t, _, err := s.syncTransfer(ctx, bizNo)
	return t, err
}

// syncTransfer 是 SyncTransfer 的实现，另外返回上游的原始答复（没有查询或查询不成功时为 nil）。
func (s *Service) syncTransfer(ctx context.Context, bizNo string) (*model.Transfer, *channel.TransferResult, error) {
	t, err := store.TransferGet(ctx, s.d.Pool, bizNo)
	if err != nil {
		return nil, nil, bizNotFound(err, "代付单不存在")
	}
	if t.Status != model.TransferProcessing {
		return t, nil, nil
	}
	l, err := s.loadChannel(ctx, s.d.Pool, t.ChannelID)
	if err != nil {
		return t, nil, err
	}
	tr, ok := l.Plugin.(channel.Transferer)
	if !ok {
		return t, nil, model.Rejected("该通道不支持代付查询")
	}
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upstreamTimeout)
	defer cancel()
	res, uerr := tr.TransferQuery(uctx, s.transferRequest(l, t))
	if uerr != nil {
		res = nil
	}
	t, err = s.settleOutcome(uctx, bizNo, res, uerr, true)
	return t, res, err
}

// SyncStats 是一轮代付状态同步的结果。
type SyncStats struct {
	Checked int `json:"checked"`
	Success int `json:"success"`
	Failed  int `json:"failed"`
	Pending int `json:"pending"`
	Errors  int `json:"errors"`  // 查询不成功的笔数（代付单保持处理中）
	Skipped int `json:"skipped"` // 因所属通道连续出错或任务超时，本轮没有查询的笔数
}

// SyncPending 同步 minAge 之前创建、仍在处理中的代付单（最多 limit 笔），供 transfer_query 任务调用。
// 各通道轮流取、按最久没查过的优先，不同通道并发、同一通道串行；某个通道连续出错时本轮跳过它剩下的
// （见 store.TransfersProcessing 与 fanout 包）。单笔查询失败只计数与记日志，不中断整轮。
func (s *Service) SyncPending(ctx context.Context, minAge time.Duration, limit int) (*SyncStats, error) {
	list, err := store.TransfersProcessing(ctx, s.d.Pool, s.d.Now().Add(-minAge), limit)
	if err != nil {
		return nil, err
	}
	var (
		st SyncStats
		mu sync.Mutex
	)
	st.Skipped = fanout.ByKey(ctx, list, func(p *store.PendingRef) int64 { return p.ChannelID }, func(ctx context.Context, p *store.PendingRef) (err error) {
		var t *model.Transfer
		done := false
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			st.Checked++
			if err != nil || !done { // !done：panic
				st.Errors++
			}
			switch {
			case t == nil:
			case t.Status == model.TransferSuccess:
				st.Success++
			case t.Status == model.TransferFailed:
				st.Failed++
			default:
				st.Pending++
			}
		}()
		if err = store.TransferTouchChecked(ctx, s.d.Pool, p.No, s.d.Now()); err != nil {
			return err
		}
		if t, err = s.SyncTransfer(ctx, p.No); err != nil {
			s.d.Logger.WarnContext(ctx, "payout: 代付查询失败", "biz_no", p.No, "channel_id", p.ChannelID, "err", err)
		}
		done = true
		return err
	})
	return &st, ctx.Err()
}

// forceFailMinAge：强制作废要求代付单至少创建这么久。首次请求可能还在路上（或上游还没落库），此时查不到不说明没有付款。
const forceFailMinAge = 5 * time.Minute

// FailTransfer 由管理员把一笔处理中的代付单作废：置为失败并退回商户扣款，结算打款的同时退回「待结算」。
// 只对处理中的代付单生效，重复调用返回 409，不会重复退回。
//
// 作废后钱会退回、可以重新付一次，所以先向上游查询：
//   - 上游已付款：代付单收敛为成功，返回 409；
//   - 上游已失败 / 已关单：按上游结果收敛为失败（扣款退回），返回该代付单；
//   - 上游明确仍在处理（含等待收款人确认）：拒绝，force 也不能绕过——这笔钱随时可能付出去。
//     微信商家转账超期未确认会自动关单，之后查询即得到失败；
//   - 上游查不到该单、查询不成功、通道已删除或不支持查询：状态未知，默认拒绝。管理员在上游后台核实没有出款后
//     可以用 force 作废（否则这类代付单会永远停在处理中），且单据须已创建 forceFailMinAge 以上。
func (s *Service) FailTransfer(ctx context.Context, bizNo, reason string, force bool) (*model.Transfer, error) {
	t, err := store.TransferGet(ctx, s.d.Pool, bizNo)
	if err != nil {
		return nil, bizNotFound(err, "代付单不存在")
	}
	if t.Status != model.TransferProcessing {
		return nil, model.Conflict("代付单当前状态为「%s」，不能作废", model.TransferStatusName(t.Status))
	}
	latest, res, qerr := s.syncTransfer(ctx, bizNo)
	if latest == nil {
		return nil, qerr
	}
	switch {
	case latest.Status == model.TransferFailed:
		return latest, nil
	case latest.Status != model.TransferProcessing:
		return nil, model.Conflict("上游确认这笔代付已付款，代付单已更新为「%s」，不能作废", model.TransferStatusName(latest.Status))
	case qerr == nil && res != nil && !res.NotFound:
		return nil, model.Conflict("上游显示这笔代付仍在处理中（可能还会付款），不能作废；请等待上游给出结果，或先在上游后台撤销")
	case !force:
		why := "上游查不到这笔代付"
		if be, ok := model.AsBizError(qerr); ok {
			why = be.Msg
		} else if qerr != nil || res == nil {
			why = "暂时无法从上游查询结果"
		}
		return nil, model.Conflict("%s，不能确定是否已付款，未作废。请到上游后台核实，确认没有出款后再勾选「已核实未出款」作废", why)
	case s.d.Now().Sub(t.CreatedAt) < forceFailMinAge:
		return nil, model.Conflict("代付单创建不足 %d 分钟，请求可能仍在途中，请稍后再试", int(forceFailMinAge/time.Minute))
	}
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = "管理员手动作废"
	}
	if err := s.finish(ctx, bizNo, false, "", truncate(reason, 200), time.Time{}); err != nil {
		return nil, err
	}
	t, err = store.TransferGet(ctx, s.d.Pool, bizNo)
	if err != nil {
		return nil, err
	}
	if t.Status != model.TransferFailed {
		// 并发下已被上游结果抢先收敛为成功
		return nil, model.Conflict("代付单状态已变化为「%s」", model.TransferStatusName(t.Status))
	}
	return t, nil
}
