package admin

import (
	"errors"
	"net/http"
	"strings"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/complaint"
	"github.com/nodeloc/goepay/internal/service/payout"
	"github.com/nodeloc/goepay/internal/store"
)

// 结算 / 代付 / 投诉相关的审计动作名。
const (
	actSettleCreate   = "settle.create"
	actSettleAutoRun  = "settle.auto_run"
	actSettleComplete = "settle.complete"
	actSettleReject   = "settle.reject"
	actSettlePay      = "settle.pay"
	actBatchCreate    = "settle.batch.create"
	actBatchComplete  = "settle.batch.complete"
	actTransferCreate = "transfer.create"
	actTransferSync   = "transfer.sync"
	actTransferFail   = "transfer.fail"
	actComplaintReply = "complaint.reply"
	actComplaintDone  = "complaint.complete"
	actComplaintSync  = "complaint.sync"
)

// ---------------------------------------------------------------- 结算

type settlementItem struct {
	model.Settlement
	StatusText     string `json:"status_text"`
	SettleTypeText string `json:"settle_type_text"`
	MerchantName   string `json:"merchant_name"`
}

func toSettlementItem(s *model.Settlement, rf *refs) settlementItem {
	return settlementItem{
		Settlement: *s, StatusText: model.SettleStatusName(s.Status), SettleTypeText: model.SettleTypeName(s.SettleType),
		MerchantName: rf.merchantName(s.MerchantID),
	}
}

func settlementFilter(r *http.Request) store.SettlementFilter {
	f := store.SettlementFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), Status: httpx.QueryInt16Ptr(r, "status"),
		SettleType: int16(httpx.QueryInt(r, "settle_type", 0)), Account: httpx.QueryString(r, "account"),
		Created: httpx.QueryTimeRange(r, "from", "to"),
	}
	if b := httpx.QueryString(r, "batch_no"); b != "" {
		f.BatchNo = &b
	} else if httpx.QueryBool(r, "unbatched", false) {
		empty := ""
		f.BatchNo = &empty
	}
	if r.URL.Query().Has("auto") {
		v := httpx.QueryBool(r, "auto", false)
		f.Auto = &v
	}
	return f
}

func (h *handler) settlementItems(r *http.Request, list []model.Settlement) ([]settlementItem, error) {
	ids := make([]int64, 0, len(list))
	for i := range list {
		ids = append(ids, list[i].MerchantID)
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		return nil, err
	}
	items := make([]settlementItem, 0, len(list))
	for i := range list {
		items = append(items, toSettlementItem(&list[i], rf))
	}
	return items, nil
}

// GET /settlements
func (h *handler) settlementList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f := settlementFilter(r)
	p := httpx.ParsePage(r)
	list, total, err := store.SettlementList(ctx, h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sums, err := store.SettlementSum(ctx, h.a.Pool, f)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	counts, err := store.CountBy(ctx, h.a.Pool, "settlements", "status")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, err := h.settlementItems(r, list)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, items, total, p, map[string]any{"summary": sums, "status_counts": statusCounts(counts, 4)})
}

// statusCounts 把「状态 → 数量」补齐为定长数组（下标即状态值）。
func statusCounts(m map[int64]int64, n int) []int64 {
	out := make([]int64, n)
	for k, v := range m {
		if k >= 0 && int(k) < n {
			out[k] = v
		}
	}
	return out
}

func (h *handler) writeSettlement(w http.ResponseWriter, r *http.Request, s *model.Settlement) {
	ctx := r.Context()
	rf, err := h.loadRefs(ctx, []int64{s.MerchantID})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := map[string]any{"settlement": toSettlementItem(s, rf)}
	if s.TransferNo != "" {
		if t, err := store.TransferGet(ctx, h.a.Pool, s.TransferNo); err == nil {
			out["transfer"] = toTransferItem(t, rf)
		}
	}
	records, err := store.BalanceRecordsByTradeNo(ctx, h.a.Pool, payout.SettleNo(s.ID))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	// 结算单号是结算单 ID 的十进制文本，可能与其它业务单号撞号：只保留本商户的结算类流水
	own := make([]model.BalanceRecord, 0, len(records))
	for _, rec := range records {
		if rec.MerchantID == s.MerchantID && (rec.BizType == model.BalSettle || rec.BizType == model.BalSettleReturn) {
			own = append(own, rec)
		}
	}
	out["balance_records"] = own
	out["actions"] = map[string]bool{
		"complete": s.Status == model.SettlePending,
		"reject":   s.Status == model.SettlePending,
		"pay":      s.Status == model.SettlePending && s.RealAmount > 0 && s.BatchNo == "", // 已归批的走线下打款
	}
	httpx.OK(w, out)
}

func (h *handler) loadSettlement(r *http.Request) (*model.Settlement, error) {
	id, err := pathInt64(r, "id")
	if err != nil {
		return nil, err
	}
	s, err := store.SettlementGet(r.Context(), h.a.Pool, id)
	if err != nil {
		return nil, notFound(err, "结算单不存在")
	}
	return s, nil
}

// GET /settlements/{id}
func (h *handler) settlementDetail(w http.ResponseWriter, r *http.Request) {
	s, err := h.loadSettlement(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.writeSettlement(w, r, s)
}

// POST /settlements {merchant_id, amount?}
// 手动为某商户生成结算单（amount 为 0 或不传 = 结算全部余额）。
func (h *handler) settlementCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MerchantID int64        `json:"merchant_id"`
		Amount     money.Amount `json:"amount"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.MerchantID <= 0 || in.Amount < 0 {
		httpx.Fail(w, r, model.BadRequest("请选择商户并填写正确的金额"))
		return
	}
	s, err := h.a.Payout.AdminCreateSettle(r.Context(), in.MerchantID, in.Amount)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actSettleCreate, idStr(s.ID), map[string]any{"merchant_id": s.MerchantID, "amount": s.Amount.String(), "fee": s.Fee.String()})
	h.writeSettlement(w, r, s)
}

// POST /settlements/auto-run
// 立即执行一轮自动结算（不受「自动结算时间」限制；每个商户每个业务日仍最多一张自动结算单）。
func (h *handler) settlementAutoRun(w http.ResponseWriter, r *http.Request) {
	res, err := h.a.Payout.AutoSettle(r.Context(), true)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actSettleAutoRun, "", map[string]any{"created": res.Created, "amount": res.Amount.String(), "failed": res.Failed})
	httpx.OK(w, res)
}

// POST /settlements/{id}/complete {result?}
func (h *handler) settlementComplete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Result string `json:"result"`
	}
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if len([]rune(in.Result)) > 200 {
		httpx.Fail(w, r, model.BadRequest("处理说明不能超过 200 个字"))
		return
	}
	s, err := h.a.Payout.CompleteSettle(r.Context(), id, strings.TrimSpace(in.Result))
	if err != nil {
		httpx.Fail(w, r, notFound(err, "结算单不存在"))
		return
	}
	h.audit(r, actSettleComplete, idStr(id), map[string]any{"merchant_id": s.MerchantID, "real_amount": s.RealAmount.String()})
	h.writeSettlement(w, r, s)
}

// POST /settlements/{id}/reject {reason}
func (h *handler) settlementReject(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	in.Reason = strings.TrimSpace(in.Reason)
	var v httpx.Validator
	v.Required("驳回原因", in.Reason).MaxLen("驳回原因", in.Reason, 200)
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	s, err := h.a.Payout.RejectSettle(r.Context(), id, in.Reason)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "结算单不存在"))
		return
	}
	h.audit(r, actSettleReject, idStr(id), map[string]any{"merchant_id": s.MerchantID, "amount": s.Amount.String(), "reason": in.Reason})
	h.writeSettlement(w, r, s)
}

// POST /settlements/{id}/pay {channel_id?}
// 一键打款：经代付通道把实际到账金额打给收款账号；结果未知时结算单保持「处理中」，由后台任务回填。
func (h *handler) settlementPay(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		ChannelID int64 `json:"channel_id"`
	}
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	s, t, err := h.a.Payout.PaySettle(r.Context(), id, in.ChannelID)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "结算单不存在"))
		return
	}
	detail := map[string]any{"merchant_id": s.MerchantID, "real_amount": s.RealAmount.String(), "channel_id": in.ChannelID}
	if t != nil {
		detail["biz_no"], detail["transfer_status"] = t.BizNo, t.Status
	}
	h.audit(r, actSettlePay, idStr(id), detail)
	h.writeSettlement(w, r, s)
}

var settlementCSVHeader = []string{
	"结算单号", "商户号", "批次号", "结算方式", "收款账号", "收款人", "结算金额", "手续费", "实际到账", "状态", "自动结算", "处理说明", "申请时间", "完成时间",
}

func settlementCSVRow(c *csvWriter, s *model.Settlement) error {
	auto := "否"
	if s.Auto {
		auto = "是"
	}
	return c.row(idStr(s.ID), idStr(s.MerchantID), s.BatchNo, model.SettleTypeName(s.SettleType), s.Account, s.Name,
		s.Amount.String(), s.Fee.String(), s.RealAmount.String(), model.SettleStatusName(s.Status), auto, s.Result,
		csvTime(s.CreatedAt), csvTimePtr(s.FinishedAt))
}

// GET /settlements/export
func (h *handler) settlementExport(w http.ResponseWriter, r *http.Request) {
	f := settlementFilter(r)
	h.audit(r, "settle.export", "", map[string]any{"merchant_id": f.MerchantID, "status": f.Status})
	c := newCSV(w, exportName("settlements", h.a.Now()), settlementCSVHeader)
	defer c.flush()
	for page := 1; c.rows < maxExportRows; page++ {
		list, _, err := store.SettlementList(r.Context(), h.a.Pool, f, store.Page{Page: page, Size: 100})
		if err != nil {
			h.a.Logger.ErrorContext(r.Context(), "admin: 导出结算记录中断", "err", err)
			return
		}
		for i := range list {
			if err := settlementCSVRow(c, &list[i]); err != nil {
				return
			}
		}
		if len(list) < 100 {
			return
		}
	}
}

// GET /settle-batches
func (h *handler) batchList(w http.ResponseWriter, r *http.Request) {
	p := httpx.ParsePage(r)
	list, total, err := store.SettleBatchList(r.Context(), h.a.Pool, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.Paged(w, list, total, p)
}

// POST /settle-batches {limit?}
// 把「待结算且尚未归批」的结算单归入一个新批次。
func (h *handler) batchCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Limit int `json:"limit"`
	}
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	b, err := h.a.Payout.CreateBatch(r.Context(), in.Limit)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actBatchCreate, b.BatchNo, map[string]any{"count": b.Count, "total_amount": b.TotalAmount.String()})
	httpx.OK(w, b)
}

// GET /settle-batches/{batch_no}
func (h *handler) batchDetail(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "batch_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "批次不存在"))
		return
	}
	d, err := h.a.Payout.GetBatch(r.Context(), no)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "批次不存在"))
		return
	}
	items, err := h.settlementItems(r, d.Items)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"batch": d.Batch, "items": items})
}

// GET /settle-batches/{batch_no}/export
// 只包含仍待结算的结算单。
func (h *handler) batchExport(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "batch_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "批次不存在"))
		return
	}
	d, err := h.a.Payout.GetBatch(r.Context(), no)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "批次不存在"))
		return
	}
	// 导出文件用来线下打款：已完成、已驳回（钱已退回商户）或正在线上打款的不能再付一次，只导出仍待结算的
	pending := make([]*model.Settlement, 0, len(d.Items))
	for i := range d.Items {
		if d.Items[i].Status == model.SettlePending {
			pending = append(pending, &d.Items[i])
		}
	}
	h.audit(r, "settle.batch.export", no, map[string]any{"count": len(pending), "skipped": len(d.Items) - len(pending)})
	c := newCSV(w, "settle-batch-"+no+".csv", settlementCSVHeader)
	for _, st := range pending {
		if err := settlementCSVRow(c, st); err != nil {
			break
		}
	}
	c.flush()
}

// POST /settle-batches/{batch_no}/complete
// 把批次内仍待结算的结算单全部标记为已完成（线下已按导出文件打款）。
func (h *handler) batchComplete(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "batch_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "批次不存在"))
		return
	}
	n, err := h.a.Payout.CompleteBatch(r.Context(), no)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "批次不存在"))
		return
	}
	h.audit(r, actBatchComplete, no, map[string]any{"completed": n})
	httpx.OK(w, map[string]any{"completed": n})
}

// ---------------------------------------------------------------- 转账付款

type transferItem struct {
	model.Transfer
	StatusText   string `json:"status_text"`
	SourceText   string `json:"source_text"`
	MerchantName string `json:"merchant_name"`
	ChannelName  string `json:"channel_name"`
}

func toTransferItem(t *model.Transfer, rf *refs) transferItem {
	return transferItem{
		Transfer: *t, StatusText: model.TransferStatusName(t.Status), SourceText: model.TransferSourceName(t.Source),
		MerchantName: rf.merchantName(t.MerchantID), ChannelName: rf.channelName(t.ChannelID),
	}
}

// GET /transfers
func (h *handler) transferList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f := store.TransferFilter{
		MerchantID: httpx.QueryInt64Ptr(r, "merchant_id"), BizNo: httpx.QueryString(r, "biz_no"), OutBizNo: httpx.QueryString(r, "out_biz_no"),
		ChannelID: httpx.QueryInt64(r, "channel_id", 0), PayType: httpx.QueryString(r, "pay_type"), Account: httpx.QueryString(r, "account"),
		Status: httpx.QueryInt16Ptr(r, "status"), Source: httpx.QueryInt16Ptr(r, "source"), Created: httpx.QueryTimeRange(r, "from", "to"),
	}
	if f.BizNo == "" && f.MerchantID == nil {
		f.Created = h.defaultRange(f.Created, 30)
	}
	p := httpx.ParsePage(r)
	list, total, err := store.TransferList(ctx, h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, 0, len(list))
	for i := range list {
		ids = append(ids, list[i].MerchantID)
	}
	rf, err := h.loadRefs(ctx, ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]transferItem, 0, len(list))
	for i := range list {
		items = append(items, toTransferItem(&list[i], rf))
	}
	counts, err := store.CountBy(ctx, h.a.Pool, "transfers", "status")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, items, total, p, map[string]any{"status_counts": statusCounts(counts, 3)})
}

// GET /transfers/channels
func (h *handler) transferChannels(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Payout.TransferChannels(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if list == nil {
		list = []payout.TransferChannel{}
	}
	httpx.OK(w, map[string]any{"items": list})
}

func (h *handler) writeTransfer(w http.ResponseWriter, r *http.Request, t *model.Transfer, status int, env *httpx.Envelope) {
	ctx := r.Context()
	rf, err := h.loadRefs(ctx, []int64{t.MerchantID})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := map[string]any{"transfer": toTransferItem(t, rf)}
	if s, err := store.SettlementGetByTransferNo(ctx, h.a.Pool, t.BizNo); err == nil && s != nil {
		out["settlement"] = toSettlementItem(s, rf)
	}
	records, err := store.BalanceRecordsByTradeNo(ctx, h.a.Pool, t.BizNo)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out["balance_records"] = orEmpty(records)
	out["actions"] = map[string]bool{"sync": t.Status == model.TransferProcessing, "fail": t.Status == model.TransferProcessing}
	if env != nil {
		env.Data = out
		httpx.JSON(w, status, env)
		return
	}
	httpx.OK(w, out)
}

// GET /transfers/{biz_no}
func (h *handler) transferDetail(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "biz_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "代付单不存在"))
		return
	}
	t, err := h.a.Payout.GetTransfer(r.Context(), 0, no)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "代付单不存在"))
		return
	}
	h.writeTransfer(w, r, t, 0, nil)
}

// POST /transfers {pay_type, account, name?, amount, channel_id?, remark?, merchant_id?, out_biz_no?}
// 后台发起转账：merchant_id 为 0（默认）时由平台出资，不扣任何商户余额；指定商户时从该商户余额扣款（金额 + 手续费）。
// out_biz_no 可作为防重复提交的幂等键。
func (h *handler) transferCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MerchantID int64        `json:"merchant_id"`
		OutBizNo   string       `json:"out_biz_no"`
		PayType    string       `json:"pay_type"`
		ChannelID  int64        `json:"channel_id"`
		Account    string       `json:"account"`
		Name       string       `json:"name"`
		Amount     money.Amount `json:"amount"`
		Remark     string       `json:"remark"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	t, err := h.a.Payout.CreateTransfer(r.Context(), payout.TransferInput{
		MerchantID: in.MerchantID, OutBizNo: strings.TrimSpace(in.OutBizNo), PayType: in.PayType, ChannelID: in.ChannelID,
		Account: in.Account, Name: in.Name, Amount: in.Amount, Remark: in.Remark, Source: model.TransferSourceAdmin,
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actTransferCreate, t.BizNo, map[string]any{
		"merchant_id": t.MerchantID, "pay_type": t.PayType, "channel_id": t.ChannelID, "amount": t.Amount.String(),
		"account": t.Account, "status": t.Status,
	})
	h.writeTransfer(w, r, t, 0, nil)
}

// POST /transfers/{biz_no}/sync
func (h *handler) transferSync(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "biz_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "代付单不存在"))
		return
	}
	t, err := h.a.Payout.SyncTransfer(r.Context(), no)
	if t == nil {
		httpx.Fail(w, r, notFound(err, "代付单不存在"))
		return
	}
	h.audit(r, actTransferSync, no, map[string]any{"status": t.Status})
	if err != nil {
		// 上游查询不成功：代付单保持处理中，连同错误一起返回
		if be, ok := model.AsBizError(err); ok {
			h.writeTransfer(w, r, t, be.HTTPStatus, &httpx.Envelope{Code: be.Code, Msg: be.Msg})
			return
		}
		httpx.Fail(w, r, err)
		return
	}
	h.writeTransfer(w, r, t, 0, nil)
}

// POST /transfers/{biz_no}/fail {reason, force?}
// 把处理中的代付单作废并退回扣款。会先向上游查询：已付款或仍在处理的拒绝；状态未知时要求 force（管理员已在上游核实未出款）。
func (h *handler) transferFail(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "biz_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "代付单不存在"))
		return
	}
	var in struct {
		Reason string `json:"reason"`
		Force  bool   `json:"force"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	in.Reason = strings.TrimSpace(in.Reason)
	var v httpx.Validator
	v.Required("作废原因", in.Reason).MaxLen("作废原因", in.Reason, 200)
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	t, err := h.a.Payout.FailTransfer(r.Context(), no, in.Reason+"（操作人："+me(r).Name+"）", in.Force)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "代付单不存在"))
		return
	}
	h.audit(r, actTransferFail, no, map[string]any{"merchant_id": t.MerchantID, "cost_amount": t.CostAmount.String(), "reason": in.Reason, "force": in.Force})
	h.writeTransfer(w, r, t, 0, nil)
}

// ---------------------------------------------------------------- 投诉

type complaintItem struct {
	model.Complaint
	StatusText   string `json:"status_text"`
	MerchantName string `json:"merchant_name"`
	ChannelName  string `json:"channel_name"`
}

// GET /complaints
func (h *handler) complaintList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f := store.ComplaintFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), ChannelID: httpx.QueryInt64(r, "channel_id", 0),
		Status: httpx.QueryInt16Ptr(r, "status"), TradeNo: httpx.QueryString(r, "trade_no"), ThirdID: httpx.QueryString(r, "third_id"),
		Created: httpx.QueryTimeRange(r, "from", "to"), Sort: httpx.QueryString(r, "sort"),
	}
	if f.Sort == "" {
		f.Sort = "-created_at" // 默认按投诉时间（上游投诉发生的时间）倒序，而不是入库顺序
	}
	p := httpx.ParsePage(r)
	list, total, err := h.a.Complaint.List(ctx, 0, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, 0, len(list))
	for i := range list {
		ids = append(ids, list[i].MerchantID)
	}
	rf, err := h.loadRefs(ctx, ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]complaintItem, 0, len(list))
	for i := range list {
		c := &list[i]
		items = append(items, complaintItem{Complaint: *c, StatusText: model.ComplaintStatusName(c.Status), MerchantName: rf.merchantName(c.MerchantID), ChannelName: rf.channelName(c.ChannelID)})
	}
	counts, err := store.CountBy(ctx, h.a.Pool, "complaints", "status")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, items, total, p, map[string]any{"status_counts": statusCounts(counts, 3)})
}

func (h *handler) writeComplaint(w http.ResponseWriter, r *http.Request, id int64) {
	d, err := h.a.Complaint.Get(r.Context(), 0, id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadRefs(r.Context(), []int64{d.MerchantID})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{
		"complaint": d, "status_text": model.ComplaintStatusName(d.Status), "merchant_name": rf.merchantName(d.MerchantID),
		"actions": map[string]bool{"reply": d.CanHandle && d.Status != model.ComplaintDone, "complete": d.CanHandle && d.Status != model.ComplaintDone},
	})
}

// GET /complaints/{id}
func (h *handler) complaintDetail(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.writeComplaint(w, r, id)
}

func adminActor(r *http.Request) complaint.Actor {
	return complaint.Actor{Type: model.AuthorAdmin, Name: me(r).Name}
}

// POST /complaints/{id}/reply {content, images?}
func (h *handler) complaintReply(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Content string   `json:"content"`
		Images  []string `json:"images"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := h.a.Complaint.Reply(r.Context(), 0, id, complaint.ReplyInput{Content: in.Content, Images: in.Images, Actor: adminActor(r)}); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actComplaintReply, idStr(id), map[string]any{"images": len(in.Images)})
	h.writeComplaint(w, r, id)
}

// POST /complaints/{id}/complete
func (h *handler) complaintComplete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := h.a.Complaint.Complete(r.Context(), 0, id, adminActor(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actComplaintDone, idStr(id), nil)
	h.writeComplaint(w, r, id)
}

// POST /complaints/sync {channel_id?}
func (h *handler) complaintSync(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ChannelID int64 `json:"channel_id"`
	}
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var (
		res *complaint.SyncResult
		err error
	)
	if in.ChannelID > 0 {
		res, err = h.a.Complaint.SyncChannel(r.Context(), in.ChannelID)
	} else {
		res, err = h.a.Complaint.Sync(r.Context())
	}
	if err != nil {
		if errors.Is(err, complaint.ErrSyncRunning) {
			httpx.Fail(w, r, complaint.ErrSyncRunning)
			return
		}
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actComplaintSync, idStr(in.ChannelID), map[string]any{"channels": res.Channels, "created": res.Created, "updated": res.Updated, "failed": res.Failed})
	httpx.OK(w, res)
}
