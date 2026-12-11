package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// 本文件：订单、回调记录、退款、余额流水、结算、代付，以及黑名单、风控、公告、日志、投诉的导入。

// 金额合计项的名字（报告里显示）。
const (
	sumBalance       = "商户余额合计"
	sumOrderAmount   = "订单金额（全部订单）"
	sumPaidAmount    = "已支付订单的买家实付"
	sumPaidMerchant  = "已支付订单的商户应得"
	sumOrderRefunded = "订单累计退款"
	sumRefundAmount  = "退款单金额"
	sumRefundDeduct  = "退款扣减的商户余额"
	sumRecordIn      = "余额流水收入"
	sumRecordOut     = "余额流水支出"
	sumSettleAmount  = "结算单金额"
	sumTransfer      = "代付金额"
)

// openingRemark 是导入器补记的期初流水的备注（也用来在校验时识别它们）。
const openingRemark = "导入期初余额（源库中更早的流水已不存在）"

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func dupHash(uid, outTradeNo string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(uid))
	h.Write([]byte{0})
	h.Write([]byte(outTradeNo))
	return h.Sum64()
}

// orderDuplicates 找出（商户，商户订单号）重复的订单并给出处理决定。
// 分两趟扫描：第一趟只按哈希计数（内存与订单数成正比但每单只占十几个字节），第二趟才收集疑似重复的订单。
func (im *importer) orderDuplicates(ctx context.Context) (map[string]dupAction, error) {
	counts := map[uint64]uint8{}
	err := im.src.Each(ctx, "order", "", func(r Row) error {
		h := dupHash(r.Str("uid"), r.Str("out_trade_no"))
		if counts[h] < 2 {
			counts[h]++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	hasDup := false
	for _, c := range counts {
		if c > 1 {
			hasDup = true
			break
		}
	}
	actions := map[string]dupAction{}
	if !hasDup {
		return actions, nil
	}
	type groupKey struct{ uid, out string }
	groups := map[groupKey][]orderBrief{}
	err = im.src.Each(ctx, "order", "", func(r Row) error {
		uid, out := r.Str("uid"), r.Str("out_trade_no")
		if counts[dupHash(uid, out)] < 2 || out == "" {
			return nil
		}
		k := groupKey{uid, out}
		groups[k] = append(groups[k], orderBrief{TradeNo: r.Trim("trade_no"), Paid: r.Int("status") != model.OrderUnpaid, AddTime: r.Str("addtime")})
		return nil
	})
	if err != nil {
		return nil, err
	}
	for k, g := range groups {
		for tradeNo, act := range resolveDuplicates(k.out, g) {
			actions[tradeNo] = act
		}
	}
	return actions, nil
}

// ---------------------------------------------------------------- order → orders (+ notify_tasks)

func (im *importer) stepOrders(ctx context.Context) error {
	st := im.rep.table("order", "orders")
	st.countSQL = `SELECT count(*) FROM orders`
	ok, err := im.src.HasTable(ctx, "order")
	if err != nil || !ok {
		return err
	}
	dups, err := im.orderDuplicates(ctx)
	if err != nil {
		return err
	}
	oc := orderContext{Channels: im.channels, Now: im.now, Expire: im.expireWindow(ctx)}
	keepDays := im.confInt(ctx, sysconf.KeyCleanupUnpaidDays, 7)
	cleanupBefore := im.now.AddDate(0, 0, -int(keepDays))
	var willBeCleaned int64
	sAmount, sPaid, sGet, sRefunded := im.sum(sumOrderAmount), im.sum(sumPaidAmount), im.sum(sumPaidMerchant), im.sum(sumOrderRefunded)
	var (
		notifyOK, notifyAbandoned, closed, noMerchant int64
		unmappedTid                                   = map[int64]int64{}
		noPaidTime                                    int64
	)
	// account 把一张订单计入源合计；skipped 为 true 时同时计入「跳过部分」。
	account := func(amount, pay, get, refunded money.Amount, paid, skipped bool) {
		add := func(s *MoneyCheck, v money.Amount) {
			s.Source += v
			if skipped {
				s.Skipped += v
			}
		}
		add(sAmount, amount)
		add(sRefunded, refunded)
		if paid {
			add(sPaid, pay)
			add(sGet, get)
		}
	}
	rawAccount := func(r Row) {
		amount, _ := yuanToFen(r.Str("money"))
		pay, _ := yuanToFen(r.Str("realmoney"))
		get, _ := yuanToFen(r.Str("getmoney"))
		refunded, _ := yuanToFen(r.Str("refundmoney"))
		account(amount, pay, get, refunded, r.Int("status") != model.OrderUnpaid, true)
	}

	_, err = im.each(ctx, "order", "trade_no", st, func(r Row) error {
		tradeNo := r.Trim("trade_no")
		act, special := dups[tradeNo]
		if special && act.Skip {
			rawAccount(r)
			im.skipRow(st, tradeNo, act.Reason+"（商户 "+r.Str("uid")+"）")
			return nil
		}
		mo, err := mapOrder(r, oc)
		if err != nil {
			if se, ok := err.(errSkip); ok {
				rawAccount(r)
				im.skipRow(st, tradeNo, se.msg)
				return nil
			}
			return err
		}
		o := mo.Order
		if special && act.NewOutTradeNo != "" {
			o.OutTradeNo = act.NewOutTradeNo
			im.rep.rewrite("order", tradeNo, act.Reason+"，商户订单号已加后缀 "+strings.TrimPrefix(act.NewOutTradeNo, r.Str("out_trade_no")))
		}
		paid := o.Status != model.OrderUnpaid
		account(o.Amount, o.PayAmount, o.MerchantAmount, o.Refunded, paid, false)
		for _, n := range mo.Notes {
			switch {
			case strings.Contains(n, "epay_tid"):
				unmappedTid[r.Int("tid")]++
			case strings.Contains(n, "缺少支付时间"):
				noPaidTime++
				im.rep.rewrite("order", tradeNo, n)
			default:
				im.rep.rewrite("order", tradeNo, n)
			}
		}
		if !im.merchants[o.MerchantID] {
			noMerchant++
		}
		if o.ClosedAt != nil {
			closed++
		}
		if !paid && o.CreatedAt.Before(cleanupBefore) {
			willBeCleaned++
		}
		st.Imported++
		err = im.w.add(ctx, "orders "+tradeNo, nil, `
			INSERT INTO orders (trade_no, out_trade_no, api_trade_no, merchant_id, biz_type, pay_type_id, channel_id, name,
				amount, pay_amount, merchant_amount, profit, refunded, rate_bp, channel_mode, status,
				notify_url, return_url, param, sign_version, client_ip, device, domain, buyer, ext,
				created_at, expire_at, paid_at, closed_at, trade_date, province)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8,
				$9, $10, $11, $12, $13, $14, $15, $16,
				$17, $18, $19, $20, $21, '', $22, $23, $24::jsonb,
				$25, $26, $27, $28, $29, $30)`,
			o.TradeNo, o.OutTradeNo, o.APITradeNo, o.MerchantID, o.BizType, o.PayTypeID, o.ChannelID, o.Name,
			int64(o.Amount), int64(o.PayAmount), int64(o.MerchantAmount), int64(o.Profit), int64(o.Refunded), int32(o.RateBP), o.ChannelMode, o.Status,
			o.NotifyURL, o.ReturnURL, o.Param, o.SignVersion, o.ClientIP, o.Domain, o.Buyer, string(o.Ext),
			o.CreatedAt, o.ExpireAt, o.PaidAt, o.ClosedAt, o.TradeDate, o.Province)
		if err != nil {
			return err
		}
		if n := mo.Notify; n != nil {
			if n.Status == model.NotifySuccess {
				notifyOK++
			} else {
				notifyAbandoned++
			}
			return im.w.add(ctx, "notify_tasks "+tradeNo, nil, `
				INSERT INTO notify_tasks (trade_no, merchant_id, status, attempts, next_at, last_at, last_code, last_error, created_at)
				VALUES ($1, $2, $3, $4, $5, $6, 0, $7, $8)`,
				n.TradeNo, n.MerchantID, n.Status, n.Attempts, n.NextAt, n.LastAt, n.LastError, n.CreatedAt)
		}
		return nil
	})
	if err != nil {
		return err
	}
	im.rep.Counters["回调记录：原系统已通知成功（notify_tasks 成功）"] = notifyOK
	im.rep.Counters["回调记录：原系统未通知成功（notify_tasks 放弃，不自动重发）"] = notifyAbandoned
	im.rep.Counters["导入时直接记为已关闭的过期未支付订单"] = closed
	if willBeCleaned > 0 {
		im.rep.warn("order", "", fmt.Sprintf("有 %d 张未支付订单的创建时间早于「未支付订单保留天数」（当前 %d 天）：后台任务（worker）的数据清理会删除它们；"+
			"如需保留这些历史记录，请在启动 worker 之前到系统设置里调大保留天数", willBeCleaned, keepDays))
	}
	if noMerchant > 0 {
		im.rep.warn("order", "", fmt.Sprintf("有 %d 张订单所属的商户不在商户表中（商户可能已被删除），订单已原样导入", noMerchant))
	}
	tids := make([]int64, 0, len(unmappedTid))
	for tid := range unmappedTid {
		tids = append(tids, tid)
	}
	sort.Slice(tids, func(i, j int) bool { return tids[i] < tids[j] })
	for _, tid := range tids {
		im.rep.rewrite("order", "", fmt.Sprintf("业务类型 tid=%d 的 %d 张订单没有对应的 GoePay 业务类型，已按普通订单导入（原值在 ext.epay_tid）", tid, unmappedTid[tid]))
	}
	return nil
}

// ---------------------------------------------------------------- refundorder → refunds

func (im *importer) stepRefunds(ctx context.Context) error {
	st := im.rep.table("refundorder", "refunds")
	st.countSQL = `SELECT count(*) FROM refunds`
	sAmount, sDeduct := im.sum(sumRefundAmount), im.sum(sumRefundDeduct)
	seen := map[string]int{}
	_, err := im.each(ctx, "refundorder", "refund_no", st, func(r Row) error {
		key := r.Trim("refund_no")
		rawAmount, _ := yuanToFen(r.Str("money"))
		rawDeduct, _ := yuanToFen(r.Str("reducemoney"))
		rf, err := mapRefund(r)
		if err != nil {
			if se, ok := err.(errSkip); ok {
				sAmount.Source, sAmount.Skipped = sAmount.Source+rawAmount, sAmount.Skipped+rawAmount
				sDeduct.Source, sDeduct.Skipped = sDeduct.Source+rawDeduct, sDeduct.Skipped+rawDeduct
				im.skipRow(st, key, se.msg)
				return nil
			}
			return err
		}
		if v, changed := uniqueSuffix(seen, strconv.FormatInt(rf.MerchantID, 10)+"\x00"+rf.OutRefundNo, rf.OutRefundNo); changed {
			im.rep.rewrite("refundorder", key, "同一商户下商户退款单号重复，已加后缀 "+strings.TrimPrefix(v, rf.OutRefundNo))
			rf.OutRefundNo = v
		}
		sAmount.Source += rf.Amount
		sDeduct.Source += rf.DeductAmount
		// 退款单有指向订单的外键：只在订单已导入时写入，否则算作跳过
		after := func(rows int64) {
			if rows == 0 {
				sAmount.Skipped += rf.Amount
				sDeduct.Skipped += rf.DeductAmount
				im.skipRow(st, key, "对应的订单 "+rf.TradeNo+" 不存在或未导入")
				return
			}
			st.Imported++
		}
		return im.w.add(ctx, "refunds "+key, after, `
			INSERT INTO refunds (refund_no, out_refund_no, trade_no, merchant_id, amount, deduct_amount, status, source, created_at, finished_at)
			SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
			WHERE EXISTS (SELECT 1 FROM orders WHERE trade_no = $3)`,
			rf.RefundNo, rf.OutRefundNo, rf.TradeNo, rf.MerchantID, int64(rf.Amount), int64(rf.DeductAmount), rf.Status, rf.Source,
			rf.CreatedAt, rf.FinishedAt)
	})
	return err
}

// ---------------------------------------------------------------- record → balance_records

func (im *importer) stepRecords(ctx context.Context) error {
	st := im.rep.table("record", "balance_records")
	st.countSQL = `SELECT count(*) FROM balance_records`
	sIn, sOut := im.sum(sumRecordIn), im.sum(sumRecordOut)
	seen := map[int64]bool{}
	unknownTypes := map[string]int64{}
	var orphan int64

	insert := func(label string, uid int64, dir int16, amount, before, after money.Amount, biz, tradeNo, remark string, at *time.Time) error {
		return im.w.add(ctx, label, nil, `
			INSERT INTO balance_records (merchant_id, direction, amount, balance_before, balance_after, biz_type, trade_no, remark, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, COALESCE($9, now()))`,
			uid, dir, int64(amount), int64(before), int64(after), biz, tradeNo, remark, at)
	}
	// opening 补记一条期初流水，让账本从 0 接到 balance。
	opening := func(uid int64, balance money.Amount, at *time.Time) error {
		st.extra++
		dir, amount := int16(model.DirIncome), balance
		if balance < 0 {
			dir, amount = model.DirExpense, -balance
		}
		im.rep.rewrite("record", "uid="+strconv.FormatInt(uid, 10),
			"源库中该商户最早的流水之前已有余额 "+balance.String()+" 元（更早的流水已不存在），已补记一条期初流水")
		return insert("balance_records 期初 uid="+strconv.FormatInt(uid, 10), uid, dir, amount, 0, balance, model.BalAdjust, "", openingRemark, at)
	}

	present, err := im.each(ctx, "record", "id", st, func(r Row) error {
		key := "id=" + r.Str("id")
		uid := r.Int("uid")
		amount, okA := yuanToFen(r.Str("money"))
		before, okB := yuanToFen(r.Str("oldmoney"))
		after, okC := yuanToFen(r.Str("newmoney"))
		var dir int16
		switch r.Int("action") {
		case 1:
			dir = model.DirIncome
		case 2:
			dir = model.DirExpense
		}
		sum := sIn
		if dir == model.DirExpense {
			sum = sOut
		}
		if okA && dir != 0 {
			sum.Source += amount
		}
		if !okA || !okB || !okC || amount < 0 || dir == 0 {
			if okA && dir != 0 {
				sum.Skipped += amount
			}
			im.skipRow(st, key, "金额或收支方向无效")
			return nil
		}
		at := optionalTime(r.Str("date"))
		if !seen[uid] {
			seen[uid] = true
			if before != 0 && im.merchants[uid] {
				openAt := at
				if at != nil {
					t := at.Add(-time.Second)
					openAt = &t
				}
				if err := opening(uid, before, openAt); err != nil {
					return err
				}
			}
		}
		if !im.merchants[uid] {
			orphan++
		}
		typ := r.Trim("type")
		biz, remark, known := recordBizType(typ)
		if !known {
			unknownTypes[typ]++
		}
		st.Imported++
		return insert("balance_records "+key, uid, dir, amount, before, after, biz, r.Trim("trade_no"), remark, at)
	})
	if err != nil || !present {
		return err
	}

	// 有余额但没有任何流水的商户：同样补记期初流水
	for _, uid := range im.importedMerchantIDs() {
		if bal := im.srcBalances[uid]; !seen[uid] && bal != 0 {
			var at *time.Time
			if t, ok := im.created[uid]; ok {
				at = &t
			}
			if err := opening(uid, bal, at); err != nil {
				return err
			}
		}
	}
	if st.extra > 0 {
		im.rep.Counters["补记的期初流水条数"] = st.extra
	}
	if orphan > 0 {
		im.rep.warn("record", "", fmt.Sprintf("有 %d 条流水所属的商户不在商户表中，已原样导入", orphan))
	}
	types := make([]string, 0, len(unknownTypes))
	for t := range unknownTypes {
		types = append(types, t)
	}
	sort.Strings(types)
	for _, t := range types {
		name := t
		if name == "" {
			name = "（空）"
		}
		im.rep.rewrite("record", "", fmt.Sprintf("流水类型「%s」共 %d 条没有对应的业务类型，已归为调账（adjust），原文保留在备注里", name, unknownTypes[t]))
	}
	return nil
}

// ---------------------------------------------------------------- batch / settle → settle_batches / settlements

func (im *importer) stepSettles(ctx context.Context) error {
	bst := im.rep.table("batch", "settle_batches")
	bst.countSQL = `SELECT count(*) FROM settle_batches`
	batches := map[string]bool{}
	_, err := im.each(ctx, "batch", "batch", bst, func(r Row) error {
		no := r.Trim("batch")
		if no == "" || batches[no] {
			im.skipRow(bst, no, "批次号为空或重复")
			return nil
		}
		batches[no] = true
		total, _ := yuanToFen(r.Str("allmoney"))
		status := int16(model.BatchOpen)
		if r.Int("status") == 1 {
			status = model.BatchDone
		}
		bst.Imported++
		return im.w.add(ctx, "settle_batches "+no, nil, `
			INSERT INTO settle_batches (batch_no, total_amount, count, status, created_at) VALUES ($1, $2, $3, $4, COALESCE($5, now()))`,
			no, int64(total), r.Int("count"), status, optionalTime(r.Str("time")))
	})
	if err != nil {
		return err
	}

	st := im.rep.table("settle", "settlements")
	st.countSQL = `SELECT count(*) FROM settlements`
	sAmount := im.sum(sumSettleAmount)
	_, err = im.each(ctx, "settle", "id", st, func(r Row) error {
		key := "id=" + r.Str("id")
		raw, _ := yuanToFen(r.Str("money"))
		sAmount.Source += raw
		s, notes, err := mapSettlement(r)
		if err != nil {
			if se, ok := err.(errSkip); ok {
				sAmount.Skipped += raw
				im.skipRow(st, key, se.msg)
				return nil
			}
			return err
		}
		for _, n := range notes {
			im.rep.rewrite("settle", key, n)
		}
		st.Imported++
		return im.w.add(ctx, "settlements "+key, nil, `
			INSERT INTO settlements (merchant_id, batch_no, auto, settle_type, account, name, amount, fee, real_amount, status,
				transfer_no, result, created_at, finished_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, COALESCE($13, now()), $14)`,
			s.MerchantID, s.BatchNo, s.Auto, s.SettleType, s.Account, s.Name, int64(s.Amount), int64(s.Fee), int64(s.RealAmount), s.Status,
			s.TransferNo, s.Result, nullTime(s.CreatedAt), s.FinishedAt)
	})
	return err
}

// ---------------------------------------------------------------- transfer → transfers

func (im *importer) stepTransfers(ctx context.Context) error {
	st := im.rep.table("transfer", "transfers")
	st.countSQL = `SELECT count(*) FROM transfers`
	sAmount := im.sum(sumTransfer)
	seen := map[string]int{}
	_, err := im.each(ctx, "transfer", "biz_no", st, func(r Row) error {
		key := r.Trim("biz_no")
		raw, _ := yuanToFen(r.Str("money"))
		sAmount.Source += raw
		t, err := mapTransfer(r)
		if err != nil {
			if se, ok := err.(errSkip); ok {
				sAmount.Skipped += raw
				im.skipRow(st, key, se.msg)
				return nil
			}
			return err
		}
		if t.OutBizNo != "" {
			if v, changed := uniqueSuffix(seen, strconv.FormatInt(t.MerchantID, 10)+"\x00"+t.OutBizNo, t.OutBizNo); changed {
				im.rep.rewrite("transfer", key, "同一商户下商户代付单号重复，已加后缀 "+strings.TrimPrefix(v, t.OutBizNo))
				t.OutBizNo = v
			}
		}
		st.Imported++
		return im.w.add(ctx, "transfers "+key, nil, `
			INSERT INTO transfers (biz_no, out_biz_no, merchant_id, pay_type, channel_id, account, name, amount, cost_amount, status,
				api_order_no, source, remark, result, created_at, paid_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, COALESCE($15, now()), $16)`,
			t.BizNo, t.OutBizNo, t.MerchantID, t.PayType, t.ChannelID, t.Account, t.Name, int64(t.Amount), int64(t.CostAmount), t.Status,
			t.APIOrderNo, t.Source, t.Remark, t.Result, nullTime(t.CreatedAt), t.PaidAt)
	})
	return err
}

// ---------------------------------------------------------------- blacklist / risk / anounce / log / complain

func (im *importer) stepBlacklist(ctx context.Context) error {
	st := im.rep.table("blacklist", "blacklist")
	st.countSQL = `SELECT count(*) FROM blacklist`
	seen := map[string]bool{}
	_, err := im.each(ctx, "blacklist", "id", st, func(r Row) error {
		key := "id=" + r.Str("id")
		kind, content := r.Int("type"), r.Trim("content")
		k := strconv.FormatInt(kind, 10) + "/" + content
		if content == "" || (kind != model.BlackBuyer && kind != model.BlackIP) || seen[k] {
			im.skipRow(st, key, "内容为空、类型不支持或重复")
			return nil
		}
		seen[k] = true
		st.Imported++
		return im.w.add(ctx, "blacklist "+key, nil, `
			INSERT INTO blacklist (kind, content, remark, expire_at, created_at) VALUES ($1, $2, $3, $4, COALESCE($5, now()))`,
			kind, content, r.Trim("remark"), optionalTime(r.Str("endtime")), optionalTime(r.Str("addtime")))
	})
	return err
}

func (im *importer) stepRisk(ctx context.Context) error {
	st := im.rep.table("risk", "risk_events")
	st.countSQL = `SELECT count(*) FROM risk_events`
	_, err := im.each(ctx, "risk", "id", st, func(r Row) error {
		st.Imported++
		return im.w.add(ctx, "risk_events id="+r.Str("id"), nil, `
			INSERT INTO risk_events (merchant_id, kind, content, url, created_at) VALUES ($1, $2, $3, $4, COALESCE($5, now()))`,
			r.Int("uid"), riskKind(r.Int("type")), r.Str("content"), r.Str("url"), optionalTime(r.Str("date")))
	})
	return err
}

func (im *importer) stepAnnouncements(ctx context.Context) error {
	st := im.rep.table("anounce", "announcements")
	st.countSQL = `SELECT count(*) FROM announcements`
	_, err := im.each(ctx, "anounce", "id", st, func(r Row) error {
		if strings.TrimSpace(r.Str("content")) == "" {
			im.skipRow(st, "id="+r.Str("id"), "公告内容为空")
			return nil
		}
		status := int16(model.StatusOff)
		if r.Int("status") == 1 {
			status = model.StatusOn
		}
		st.Imported++
		return im.w.add(ctx, "announcements id="+r.Str("id"), nil, `
			INSERT INTO announcements (content, color, sort, status, created_at) VALUES ($1, $2, $3, $4, COALESCE($5, now()))`,
			r.Str("content"), r.Trim("color"), r.Int("sort"), status, optionalTime(r.Str("addtime")))
	})
	return err
}

func (im *importer) stepLogs(ctx context.Context) error {
	st := im.rep.table("log", "audit_logs")
	st.countSQL = `SELECT count(*) FROM audit_logs WHERE detail->>'source' = 'epay'`
	_, err := im.each(ctx, "log", "id", st, func(r Row) error {
		uid := r.Int("uid")
		actorType, action := mapLog(r.Str("type"), uid)
		actorID := uid
		if actorType == model.ActorAdmin {
			actorID = im.adminIDs[uid] // 找不到对应管理员时为 0
		}
		detail := map[string]any{"source": "epay", "type": r.Trim("type")}
		if v := r.Trim("city"); v != "" {
			detail["city"] = v
		}
		if v := r.Trim("data"); v != "" {
			detail["data"] = v
		}
		detailJSON, _ := json.Marshal(detail)
		st.Imported++
		return im.w.add(ctx, "audit_logs id="+r.Str("id"), nil, `
			INSERT INTO audit_logs (actor_type, actor_id, action, target, detail, ip, created_at)
			VALUES ($1, $2, $3, '', $4::jsonb, $5, COALESCE($6, now()))`,
			actorType, actorID, action, string(detailJSON), r.Trim("ip"), optionalTime(r.Str("date")))
	})
	return err
}

func (im *importer) stepComplaints(ctx context.Context) error {
	st := im.rep.table("complain", "complaints")
	st.countSQL = `SELECT count(*) FROM complaints`
	seen := map[string]bool{}
	_, err := im.each(ctx, "complain", "id", st, func(r Row) error {
		key := "id=" + r.Str("id")
		channelID, thirdID := r.Int("channel"), r.Trim("thirdid")
		k := strconv.FormatInt(channelID, 10) + "/" + thirdID
		if thirdID == "" || seen[k] {
			im.skipRow(st, key, "上游投诉单号为空或重复")
			return nil
		}
		seen[k] = true
		status := r.Int("status")
		if status < model.ComplaintPending || status > model.ComplaintDone {
			status = model.ComplaintProcessing
		}
		amount, _ := yuanToFen(r.Str("money"))
		if amount < 0 {
			amount = 0
		}
		detail := map[string]any{"source": "epay"}
		if v := r.Trim("info"); v != "" {
			var parsed any
			if json.Unmarshal([]byte(v), &parsed) == nil {
				detail["info"] = parsed
			} else {
				detail["info"] = v
			}
		}
		if v := r.Trim("trade_no_list"); v != "" {
			detail["trade_no_list"] = v
		}
		detailJSON, _ := json.Marshal(detail)
		created := optionalTime(r.Str("addtime"))
		updated := optionalTime(r.Str("edittime"))
		if updated == nil {
			updated = created
		}
		st.Imported++
		return im.w.add(ctx, "complaints "+key, nil, `
			INSERT INTO complaints (channel_id, merchant_id, trade_no, third_id, kind, title, content, phone, amount, status, detail,
				created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, COALESCE($12, now()), COALESCE($13, now()))`,
			channelID, r.Int("uid"), r.Trim("trade_no"), thirdID, r.Trim("type"), r.Str("title"), r.Str("content"), r.Trim("phone"),
			int64(amount), status, string(detailJSON), created, updated)
	})
	return err
}
