package payout

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// settleRules 是对某个商户生效的结算规则（系统设置 + 商户组覆盖）。
type settleRules struct {
	Open   int64
	Min    money.Amount
	Rate   money.BP
	FeeMin money.Amount
	FeeMax money.Amount
	Types  []int16 // 允许的收款方式
}

func (r settleRules) manualOpen() bool { return r.Open == SettleManual || r.Open == SettleBoth }
func (r settleRules) autoOpen() bool   { return r.Open == SettleAuto || r.Open == SettleBoth }
func (r settleRules) fee(amount money.Amount) money.Amount {
	return calcFee(amount, r.Rate, r.FeeMin, r.FeeMax)
}

func (s *Service) settleRules(ctx context.Context, q db.Querier, groupID int64) settleRules {
	c := s.d.Conf
	r := settleRules{
		Open:   c.GetInt(ctx, sysconf.KeySettleOpen),
		Min:    c.GetAmount(ctx, sysconf.KeySettleMinAmount),
		Rate:   c.GetBP(ctx, sysconf.KeySettleRateBP),
		FeeMin: c.GetAmount(ctx, sysconf.KeySettleFeeMin),
		FeeMax: c.GetAmount(ctx, sysconf.KeySettleFeeMax),
	}
	for _, v := range c.GetList(ctx, sysconf.KeySettleTypes) {
		if n, err := strconv.ParseInt(v, 10, 16); err == nil && model.ValidSettleType(int16(n)) {
			r.Types = append(r.Types, int16(n))
		}
	}
	gs := s.groupSettings(ctx, q, groupID)
	if gs.SettleRateBP != nil {
		r.Rate = *gs.SettleRateBP
	}
	if gs.SettleFeeMin != nil {
		r.FeeMin = *gs.SettleFeeMin
	}
	if gs.SettleFeeMax != nil {
		r.FeeMax = *gs.SettleFeeMax
	}
	if gs.SettleMinAmount != nil {
		r.Min = *gs.SettleMinAmount
	}
	return r
}

// SettleQuote 是商户当前的结算规则与试算结果（商户中心「申请结算」页展示用）。
type SettleQuote struct {
	SettleOpen   int64        `json:"settle_open"`   // 0 关 1 自动 2 手动 3 皆可
	ManualOpen   bool         `json:"manual_open"`   // 是否允许手动申请
	AutoOpen     bool         `json:"auto_open"`     // 是否开启每日自动结算
	MinAmount    money.Amount `json:"min_amount"`    // 最低结算金额
	RateBP       money.BP     `json:"rate_bp"`       // 手续费率
	FeeMin       money.Amount `json:"fee_min"`       //
	FeeMax       money.Amount `json:"fee_max"`       // 0 = 不封顶
	AllowedTypes []int16      `json:"allowed_types"` // 允许的收款方式
	Balance      money.Amount `json:"balance"`       // 当前可用余额
	Amount       money.Amount `json:"amount"`        // 本次试算的结算金额
	Fee          money.Amount `json:"fee"`           //
	RealAmount   money.Amount `json:"real_amount"`   // 实际到账
	SettleType   int16        `json:"settle_type"`
	Account      string       `json:"account"`
	Name         string       `json:"name"`
	CanApply     bool         `json:"can_apply"`
	Reason       string       `json:"reason"` // 不能申请时的原因
}

// SettleQuote 返回商户的结算规则，并按 amount（0 = 全部余额）试算手续费与到账金额。不改动任何数据。
func (s *Service) SettleQuote(ctx context.Context, merchantID int64, amount money.Amount) (*SettleQuote, error) {
	m, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, bizNotFound(err, "商户不存在")
	}
	r := s.settleRules(ctx, s.d.Pool, m.GroupID)
	q := &SettleQuote{
		SettleOpen: r.Open, ManualOpen: r.manualOpen(), AutoOpen: r.autoOpen(),
		MinAmount: r.Min, RateBP: r.Rate, FeeMin: r.FeeMin, FeeMax: r.FeeMax, AllowedTypes: r.Types,
		Balance: m.Balance, SettleType: m.SettleType, Account: m.SettleAccount, Name: m.SettleName,
	}
	if q.AllowedTypes == nil {
		q.AllowedTypes = []int16{}
	}
	amt, err := checkSettle(m, r, amount, modeManual)
	if amt > 0 {
		q.Amount = amt
		q.Fee = r.fee(amt)
		if q.Fee < amt {
			q.RealAmount = amt - q.Fee
		}
	}
	if err != nil {
		q.Reason = model.ErrMsg(err, "暂时无法申请结算")
		return q, nil
	}
	q.CanApply = true
	return q, nil
}

type settleMode int

const (
	modeManual settleMode = iota // 商户手动申请：校验开关、门槛、账号
	modeAuto                     // 定时任务：校验门槛、账号；全部余额
	modeAdmin                    // 后台代商户生成：只校验账号与余额
)

// errSkip 表示自动结算时该商户本轮不满足条件（不是错误）。
var errSkip = errors.New("payout: skip")

// checkSettle 校验能否结算并返回实际结算金额（amount 为 0 表示全部余额）。m 应是已锁定的最新商户行。
func checkSettle(m *model.Merchant, r settleRules, amount money.Amount, mode settleMode) (money.Amount, error) {
	if mode == modeManual && !r.manualOpen() {
		return 0, model.Rejected("当前未开放手动申请结算")
	}
	if mode != modeAdmin {
		if m.Status != model.MerchantNormal {
			return 0, model.Rejected("商户状态异常，无法结算")
		}
		if m.SettleStatus != model.StatusOn {
			return 0, model.Rejected("该商户的结算功能已关闭")
		}
	}
	if m.SettleAccount == "" {
		return 0, model.Rejected("请先填写结算账号")
	}
	if !model.ValidSettleType(m.SettleType) {
		return 0, model.Rejected("结算方式无效，请重新设置结算账号")
	}
	if mode != modeAdmin && len(r.Types) > 0 && !slices.Contains(r.Types, m.SettleType) {
		return 0, model.Rejected("当前不支持结算到%s，请更换结算方式", model.SettleTypeName(m.SettleType))
	}
	if amount < 0 {
		return 0, model.BadRequest("结算金额不正确")
	}
	amt := amount
	if amt == 0 {
		amt = m.Balance
	}
	if amt <= 0 {
		return 0, model.Rejected("没有可结算的余额")
	}
	if amt > m.Balance {
		return amt, model.ErrInsufficientBalance.WithMsg("可结算余额不足")
	}
	if mode != modeAdmin && amt < r.Min {
		return amt, model.Rejected("结算金额不能低于 %s 元", r.Min)
	}
	if r.fee(amt) >= amt {
		return amt, model.Rejected("结算金额不足以支付手续费")
	}
	return amt, nil
}

// createSettle 在一个事务内完成：锁商户行 → 校验 → 插入结算单 → 扣余额。事务内只使用事务连接。
func (s *Service) createSettle(ctx context.Context, merchantID int64, amount money.Amount, mode settleMode) (*model.Settlement, error) {
	// 规则在事务之外读取：配置快照过期时会另取连接加载，不能在持有事务连接时发生（连接池耗尽会互相等待）
	m0, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, bizNotFound(err, "商户不存在")
	}
	r := s.settleRules(ctx, s.d.Pool, m0.GroupID)
	var out *model.Settlement
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		m, err := store.MerchantGetForUpdate(ctx, tx, merchantID)
		if err != nil {
			return bizNotFound(err, "商户不存在")
		}
		amt, err := checkSettle(m, r, amount, mode)
		if err != nil {
			if mode == modeAuto {
				return errSkip
			}
			return err
		}
		remark := "申请结算"
		if mode == modeAuto {
			// 每商户每个业务日最多一张自动结算单：任务重跑、手动触发都不会重复生成
			dayStart := model.DateOf(s.d.Now()).Time()
			exists, err := store.SettlementAutoExistsSince(ctx, tx, m.ID, dayStart)
			if err != nil {
				return err
			}
			if exists {
				return errSkip
			}
			remark = "自动结算"
		} else if mode == modeAdmin {
			remark = "后台生成结算单"
		}
		fee := r.fee(amt)
		st := &model.Settlement{
			MerchantID: m.ID, Auto: mode == modeAuto,
			SettleType: m.SettleType, Account: m.SettleAccount, Name: m.SettleName,
			Amount: amt, Fee: fee, RealAmount: amt - fee,
			Status: model.SettlePending, CreatedAt: s.d.Now(),
		}
		if err := store.SettlementInsert(ctx, tx, st); err != nil {
			return fmt.Errorf("payout: 写入结算单失败：%w", err)
		}
		if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
			MerchantID: m.ID, Direction: model.DirExpense, Amount: amt,
			BizType: model.BalSettle, TradeNo: SettleNo(st.ID), Remark: remark,
		}); err != nil {
			return err
		}
		out = st
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ApplySettle 商户手动申请结算：校验开关与最低金额，事务内扣余额并生成结算单。amount 为 0 表示结算全部余额。
//
// 可能返回的业务错误：未开放手动结算 / 商户或结算功能被关闭 / 未填写结算账号 / 收款方式不被允许 /
// 低于最低结算金额 / 余额不足（model.ErrInsufficientBalance）/ 金额不足以支付手续费。
// 并发安全：同一商户的并发申请被商户行锁串行化，不会超扣。
func (s *Service) ApplySettle(ctx context.Context, merchantID int64, amount money.Amount) (*model.Settlement, error) {
	return s.createSettle(ctx, merchantID, amount, modeManual)
}

// AdminCreateSettle 后台为某商户生成结算单（不受结算开关、最低金额与商户状态限制；仍要求填写了结算账号且余额足够）。
// amount 为 0 表示结算全部余额。
func (s *Service) AdminCreateSettle(ctx context.Context, merchantID int64, amount money.Amount) (*model.Settlement, error) {
	return s.createSettle(ctx, merchantID, amount, modeAdmin)
}

// AutoSettleResult 是一轮自动结算的结果。
type AutoSettleResult struct {
	Ran     bool         `json:"ran"`     // false 表示本轮未执行（见 Reason）
	Reason  string       `json:"reason"`  // 未执行的原因
	Created int          `json:"created"` // 生成的结算单数
	Amount  money.Amount `json:"amount"`  // 结算金额合计
	Failed  int          `json:"failed"`  // 处理失败的商户数（下一轮重试）
}

// AutoSettle 为余额达到门槛且填写了结算账号的商户生成结算单（settle_auto 任务调用）。
//
// 仅在系统设置开启自动结算时执行。force 为 false 时还要求：当前时间已过「自动结算时间」且今天尚未完成过一轮；
// force 为 true（后台手动触发）跳过这两项检查。无论哪种方式，每个商户每个业务日最多生成一张自动结算单。
func (s *Service) AutoSettle(ctx context.Context, force bool) (*AutoSettleResult, error) {
	res := &AutoSettleResult{}
	conf := s.d.Conf
	if open := conf.GetInt(ctx, sysconf.KeySettleOpen); open != SettleAuto && open != SettleBoth {
		res.Reason = "未开启自动结算"
		return res, nil
	}
	now := s.d.Now()
	today := model.DateOf(now).String()
	if !force {
		if int64(now.In(model.Location).Hour()) < conf.GetInt(ctx, sysconf.KeySettleAutoHour) {
			res.Reason = "尚未到自动结算时间"
			return res, nil
		}
		// 标记直接读库，避免进程内配置快照的延迟导致重复执行
		if c, err := store.SysConfigGet(ctx, s.d.Pool, sysconf.KeySettleAutoLastDay); err == nil && c.V == today {
			res.Reason = "今天已完成自动结算"
			return res, nil
		}
	}
	res.Ran = true
	var afterID int64
	for {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		// 门槛由 createSettle 按商户组规则逐个判定，这里只取「有余额」的候选
		batch, err := store.MerchantSettleCandidates(ctx, s.d.Pool, 1, afterID, 200)
		if err != nil {
			return res, err
		}
		if len(batch) == 0 {
			break
		}
		for _, m := range batch {
			afterID = m.ID
			st, err := s.createSettle(ctx, m.ID, 0, modeAuto)
			switch {
			case errors.Is(err, errSkip):
			case err != nil:
				res.Failed++
				s.d.Logger.ErrorContext(ctx, "payout: 自动结算失败", "merchant_id", m.ID, "err", err)
			default:
				res.Created++
				res.Amount += st.Amount
			}
		}
	}
	if res.Failed == 0 {
		if err := conf.Set(ctx, sysconf.KeySettleAutoLastDay, today); err != nil {
			s.d.Logger.WarnContext(ctx, "payout: 记录自动结算日期失败", "err", err)
		}
	}
	return res, nil
}

// CompleteSettle 把待结算的结算单标记为已完成（线下已打款）。result 为处理说明，可空。
// 打款中的结算单不能直接标记完成：请先同步或作废对应的代付单。
func (s *Service) CompleteSettle(ctx context.Context, id int64, result string) (*model.Settlement, error) {
	st, err := store.SettlementGet(ctx, s.d.Pool, id)
	if err != nil {
		return nil, bizNotFound(err, "结算单不存在")
	}
	now := s.d.Now()
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		hit, err := store.SettlementMark(ctx, tx, id, []int16{model.SettlePending}, model.SettleDone, result, &now)
		if err != nil {
			return err
		}
		if !hit {
			return model.Conflict("结算单当前状态为「%s」，不能标记完成", model.SettleStatusName(st.Status))
		}
		return s.postSettleDone(ctx, tx, st, 0) // 线下打款：借 结算在途 / 贷 平台出款账户、结算手续费收入
	})
	if err != nil {
		return nil, err
	}
	return store.SettlementGet(ctx, s.d.Pool, id)
}

// RejectSettle 驳回待结算的结算单，并把结算金额全额退回商户余额（同一事务）。重复驳回返回 409，不会重复退回。
func (s *Service) RejectSettle(ctx context.Context, id int64, reason string) (*model.Settlement, error) {
	var out *model.Settlement
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		st, err := store.SettlementGetForUpdate(ctx, tx, id)
		if err != nil {
			return bizNotFound(err, "结算单不存在")
		}
		if st.Status != model.SettlePending {
			return model.Conflict("结算单当前状态为「%s」，不能驳回", model.SettleStatusName(st.Status))
		}
		now := s.d.Now()
		if reason == "" {
			reason = "已驳回"
		}
		hit, err := store.SettlementMark(ctx, tx, id, []int16{model.SettlePending}, model.SettleRejected, reason, &now)
		if err != nil {
			return err
		}
		if !hit {
			return model.Conflict("结算单状态已变化，请刷新后重试")
		}
		if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
			MerchantID: st.MerchantID, Direction: model.DirIncome, Amount: st.Amount,
			BizType: model.BalSettleReturn, TradeNo: SettleNo(st.ID), Remark: "结算驳回退回",
		}); err != nil {
			return err
		}
		out, err = store.SettlementGet(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// errBatched：结算单已归入线下打款批次。批次文件可能已经导出并正在线下付款，再经通道打款会付两次。
func errBatched(batchNo string) error {
	return model.Rejected("该结算单已归入批次 %s 线下打款，不能再在线打款；如线下没有付款，请驳回后重新生成结算单", batchNo)
}

// PaySettle 一键打款：经代付通道把结算单的实际到账金额打给收款账号（Source=结算打款，平台出资，不再扣商户余额）。
//
// 事务内把结算单置为「处理中」并关联代付单，然后调用上游；代付成功自动把结算单置为已完成，
// 明确失败退回「待结算」（可更换通道重试或驳回），结果未知保持处理中，由 transfer_query 任务收敛。
// channelID 为 0 时按系统设置 / 自动选择通道。已归入批次的结算单不能在线打款（见 errBatched）。
func (s *Service) PaySettle(ctx context.Context, id, channelID int64) (*model.Settlement, *model.Transfer, error) {
	st, err := store.SettlementGet(ctx, s.d.Pool, id)
	if err != nil {
		return nil, nil, bizNotFound(err, "结算单不存在")
	}
	if st.Status != model.SettlePending {
		return nil, nil, model.Conflict("结算单当前状态为「%s」，不能打款", model.SettleStatusName(st.Status))
	}
	if st.BatchNo != "" {
		return nil, nil, errBatched(st.BatchNo)
	}
	payType := TransferTypeOfSettle(st.SettleType)
	if payType == "" {
		return nil, nil, model.Rejected("结算单的收款方式无效")
	}
	in := TransferInput{
		PayType: payType, ChannelID: channelID, Account: st.Account, Name: st.Name, Amount: st.RealAmount,
		Remark: "结算打款 #" + SettleNo(st.ID), Source: model.TransferSourceSettle,
	}
	t, err := s.createTransfer(ctx, in, func(ctx context.Context, tx pgx.Tx, t *model.Transfer) error {
		cur, err := store.SettlementGetForUpdate(ctx, tx, id)
		if err != nil {
			return bizNotFound(err, "结算单不存在")
		}
		if cur.Status != model.SettlePending || cur.RealAmount != t.Amount {
			return model.Conflict("结算单状态已变化，请刷新后重试")
		}
		if cur.BatchNo != "" { // 预检之后刚被归入批次
			return errBatched(cur.BatchNo)
		}
		if _, err := store.SettlementMark(ctx, tx, id, []int16{model.SettlePending}, model.SettleProcessing, "打款处理中", nil); err != nil {
			return err
		}
		_, err = store.SettlementSetTransfer(ctx, tx, id, t.BizNo)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	st, err = store.SettlementGet(ctx, s.d.Pool, id)
	if err != nil {
		return nil, t, err
	}
	return st, t, nil
}

// ---------------------------------------------------------------- 批次

// CreateBatch 把「待结算且尚未归批」的结算单归入一个新批次（按 id 升序最多 limit 条，<=0 不限）。
// 没有可归批的结算单时返回 422。
func (s *Service) CreateBatch(ctx context.Context, limit int) (*model.SettleBatch, error) {
	var out *model.SettleBatch
	for attempt := 0; ; attempt++ {
		b := &model.SettleBatch{BatchNo: s.d.IDGen.BatchNo(ctx), Status: model.BatchOpen, CreatedAt: s.d.Now()}
		err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
			if err := store.SettleBatchInsert(ctx, tx, b); err != nil {
				return err
			}
			count, total, err := store.SettlementsAssignBatch(ctx, tx, b.BatchNo, limit)
			if err != nil {
				return err
			}
			if count == 0 {
				return model.Rejected("没有待结算且未归批的结算单")
			}
			if _, err := store.SettleBatchUpdateTotals(ctx, tx, b.BatchNo, total, count); err != nil {
				return err
			}
			b.Count, b.TotalAmount = count, total
			return nil
		})
		if err != nil {
			if db.IsUniqueViolation(err) && attempt < 2 {
				continue // 批次号碰撞：重新取号
			}
			return nil, err
		}
		out = b
		break
	}
	return out, nil
}

// BatchDetail 是批次及其结算单。
type BatchDetail struct {
	Batch *model.SettleBatch `json:"batch"`
	Items []model.Settlement `json:"items"`
}

// GetBatch 返回批次及其全部结算单。
func (s *Service) GetBatch(ctx context.Context, batchNo string) (*BatchDetail, error) {
	b, err := store.SettleBatchGet(ctx, s.d.Pool, batchNo)
	if err != nil {
		return nil, bizNotFound(err, "结算批次不存在")
	}
	items, err := store.SettlementsByBatch(ctx, s.d.Pool, batchNo)
	if err != nil {
		return nil, err
	}
	return &BatchDetail{Batch: b, Items: items}, nil
}

// CompleteBatch 把批次内仍待结算的结算单全部标记为已完成；批次内不再有未结束的结算单时把批次置为已完成。
// 返回本次标记完成的结算单数。
func (s *Service) CompleteBatch(ctx context.Context, batchNo string) (int64, error) {
	var n int64
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		if _, err := store.SettleBatchGet(ctx, tx, batchNo); err != nil {
			return bizNotFound(err, "结算批次不存在")
		}
		done, err := store.SettlementsMarkDoneByBatchReturning(ctx, tx, batchNo, s.d.Now())
		if err != nil {
			return err
		}
		n = int64(len(done))
		for i := range done {
			if err := s.postSettleDone(ctx, tx, &done[i], 0); err != nil {
				return err
			}
		}
		open, err := store.SettlementsOpenInBatch(ctx, tx, batchNo)
		if err != nil {
			return err
		}
		if open == 0 {
			_, err = store.SettleBatchMarkDone(ctx, tx, batchNo)
		}
		return err
	})
	return n, err
}
