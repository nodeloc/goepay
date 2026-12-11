package merchant

// 商户增值（站内转账、用户组购买、保证金、邀请返利、实名认证）的商户中心接口。
// 业务规则全部在 service/growth；这里只做参数解析、二次验证、数据范围（只认会话里的商户 ID）与 DTO 组装。
// 接口清单见 docs/CONSOLE_API_MERCHANT.md「商户增值」一节。

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/store"
)

// 资金明细的类型字典（GET /dict 的 balance_biz_type）追加商户增值的流水类型。
func init() {
	balanceBizTypes = append(balanceBizTypes,
		model.BalInnerTransferOut, model.BalInnerTransferFee, model.BalInnerTransferIn, model.BalGroupBuy,
		model.BalDepositIn, model.BalDepositOut, model.BalInviteRebate, model.BalInviteReverse)
}

// mountGrowth 注册商户增值接口（挂在需要登录的路由组里）。
func (h *handler) mountGrowth(r chi.Router) {
	// 站内转账
	r.Get("/inner-transfer/config", h.innerTransferConfig)
	r.With(h.limit("payee-lookup", 20, time.Minute)).Post("/inner-transfer/payee", h.innerTransferPayee)
	r.Get("/inner-transfers", h.innerTransferList)
	r.With(h.limit("inner-transfer", 10, time.Minute)).Post("/inner-transfers", h.innerTransferCreate)
	r.Get("/inner-transfers/{transfer_no}", h.innerTransferDetail)

	// 用户组购买
	r.Get("/group", h.groupOverview)
	r.Get("/group/quote", h.groupQuote)
	r.With(h.limit("group-buy", 10, time.Minute)).Post("/group/buy", h.groupBuy)
	r.Get("/group/orders", h.groupOrderList)

	// 保证金
	r.Get("/deposit", h.depositView)
	r.Get("/deposit/records", h.depositRecordList)
	r.With(h.limit("deposit-pay", 10, time.Minute)).Post("/deposit/pay", h.depositPay)

	// 邀请返利
	r.Get("/invite", h.inviteOverview)
	r.Get("/invite/invitees", h.inviteeList)
	r.Get("/invite/rebates", h.rebateList)
	r.Get("/invite/codes", h.inviteCodeList)
	r.With(h.limit("invite-code", 20, time.Minute)).Post("/invite/codes", h.inviteCodeCreate)
	r.Delete("/invite/codes/{id}", h.inviteCodeDelete)

	// 实名认证
	r.Get("/realname", h.realnameView)
	r.With(h.limit("realname", 10, time.Minute)).Post("/realname", h.realnameSubmit)
	r.Post("/realname/withdraw", h.realnameWithdraw)
}

// ---------------------------------------------------------------- 站内转账

// innerTransferConfig GET /inner-transfer/config：规则、今日已转出、可用余额。
func (h *handler) innerTransferConfig(w http.ResponseWriter, r *http.Request) {
	m := current(r)
	rules := h.a.Growth.TransferRules(r.Context())
	used, err := h.a.Growth.TransferDayUsed(r.Context(), m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var left *money.Amount
	if rules.DayLimit > 0 {
		v := max(rules.DayLimit-used, 0)
		left = &v
	}
	httpx.OK(w, map[string]any{
		"open": rules.Open, "min": rules.Min, "max": rules.Max, "day_limit": rules.DayLimit, "rate_bp": rules.RateBP,
		"day_used": used, "day_left": left, "balance": m.Balance, "has_password": m.PasswordHash != "",
	})
}

// innerTransferPayee POST /inner-transfer/payee {account}：按商户 ID / 邮箱 / 手机号查找收款方（遮挡后返回）。
// 用 POST 是为了不让邮箱、手机号出现在访问日志的 URL 里。
func (h *handler) innerTransferPayee(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Account string `json:"account"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p, err := h.a.Growth.LookupPayee(r.Context(), auth.MerchantID(r.Context()), in.Account)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, p)
}

type innerTransferReq struct {
	ToID      int64        `json:"to_id"`
	Amount    money.Amount `json:"amount"`
	Remark    string       `json:"remark"`
	RequestID string       `json:"request_id"`
	Password  string       `json:"password"`
}

// innerTransferCreate POST /inner-transfers：站内转账（二次验证登录密码；request_id 幂等）。
func (h *handler) innerTransferCreate(w http.ResponseWriter, r *http.Request) {
	var in innerTransferReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ctx := r.Context()
	m := current(r)
	var v httpx.Validator
	v.Check(in.ToID > 0, "请选择收款商户").
		Check(in.Amount > 0 && in.Amount <= money.MaxAmount, "转账金额不正确").
		Required("请求编号", in.RequestID).MaxLen("备注", strings.TrimSpace(in.Remark), 100)
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !h.a.Growth.TransferRules(ctx).Open {
		httpx.Fail(w, r, model.ErrFeatureClosed.WithMsg("站内转账暂未开放"))
		return
	}
	if err := h.a.Account.Reauth(ctx, m.ID, in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	t, replayed, err := h.a.Growth.Transfer(ctx, growth.TransferInput{
		FromID: m.ID, ToID: in.ToID, Amount: in.Amount, RequestID: strings.TrimSpace(in.RequestID),
		Remark: in.Remark, IP: httpx.ClientIP(r),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, err := h.innerTransferDTOs(r, m.ID, []model.InnerTransfer{*t})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := items[0]
	out.Replayed = replayed
	httpx.OK(w, out)
}

type innerTransferDTO struct {
	TransferNo       string       `json:"transfer_no"`
	Direction        string       `json:"direction"` // out 转出 / in 转入
	CounterpartyID   int64        `json:"counterparty_id"`
	CounterpartyName string       `json:"counterparty_name"` // 对方的遮挡名称
	Amount           money.Amount `json:"amount"`            // 对方到账 / 本方到账金额
	Fee              money.Amount `json:"fee"`               // 手续费（仅转出方有值，转入方恒为 0.00）
	Total            money.Amount `json:"total"`             // 本方余额变动合计：转出 = amount + fee，转入 = amount
	Remark           string       `json:"remark"`
	CreatedAt        time.Time    `json:"created_at"`
	Replayed         bool         `json:"replayed"` // 仅创建接口有意义：true 表示重复提交，返回的是第一次的结果；列表里恒为 false
}

func (h *handler) innerTransferDTOs(r *http.Request, self int64, list []model.InnerTransfer) ([]innerTransferDTO, error) {
	ids := make([]int64, 0, len(list))
	for _, t := range list {
		if t.FromID == self {
			ids = append(ids, t.ToID)
		} else {
			ids = append(ids, t.FromID)
		}
	}
	names, err := h.a.Growth.MaskedMerchants(r.Context(), ids)
	if err != nil {
		return nil, err
	}
	out := make([]innerTransferDTO, len(list))
	for i, t := range list {
		d := innerTransferDTO{TransferNo: t.TransferNo, Amount: t.Amount, Remark: t.Remark, CreatedAt: t.CreatedAt}
		if t.FromID == self {
			d.Direction, d.CounterpartyID, d.Fee, d.Total = "out", t.ToID, t.Fee, t.Amount+t.Fee
		} else {
			d.Direction, d.CounterpartyID, d.Total = "in", t.FromID, t.Amount
		}
		if p := names[d.CounterpartyID]; p != nil {
			d.CounterpartyName = p.Name
		}
		out[i] = d
	}
	return out, nil
}

// innerTransferList GET /inner-transfers：本商户转出与转入的记录。参数：direction（out / in）、transfer_no、created_from、created_to。
func (h *handler) innerTransferList(w http.ResponseWriter, r *http.Request) {
	mid := auth.MerchantID(r.Context())
	f := store.InnerTransferFilter{MerchantID: mid}
	switch httpx.QueryString(r, "direction") {
	case "":
	case "out":
		f.MerchantID, f.FromID = 0, mid
	case "in":
		f.MerchantID, f.ToID = 0, mid
	default:
		httpx.Fail(w, r, model.BadRequest("参数 direction 应为 out 或 in"))
		return
	}
	var err error
	if f.TransferNo, err = queryNo(r, "transfer_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	tr, err := queryTimeRange(r, "created_from", "created_to")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = boundedRange(tr, h.a.Now(), f.TransferNo != ""); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	list, total, err := store.InnerTransferList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, err := h.innerTransferDTOs(r, mid, list)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.Paged(w, items, total, p)
}

// innerTransferDetail GET /inner-transfers/{transfer_no}：本商户是付款方或收款方才可见，否则 404。
func (h *handler) innerTransferDetail(w http.ResponseWriter, r *http.Request) {
	mid := auth.MerchantID(r.Context())
	no := chi.URLParam(r, "transfer_no")
	if !validNo(no) {
		httpx.Fail(w, r, model.NotFound("转账记录不存在"))
		return
	}
	t, err := h.a.Growth.TransferOf(r.Context(), mid, no)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, err := h.innerTransferDTOs(r, mid, []model.InnerTransfer{*t})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, items[0])
}

// ---------------------------------------------------------------- 用户组购买

// groupOverview GET /group：当前用户组与可购买的用户组（含 1 个周期的报价）。
func (h *handler) groupOverview(w http.ResponseWriter, r *http.Request) {
	ov, err := h.a.Growth.GroupOverview(r.Context(), auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, groupOverviewDTO(ov))
}

func groupOverviewDTO(ov *growth.GroupOverview) map[string]any {
	plans := make([]map[string]any, len(ov.Plans))
	for i, p := range ov.Plans {
		plans[i] = map[string]any{
			"group_id": p.GroupID, "name": p.Name, "price": p.Price, "duration_days": p.DurationDays, "sort": p.Sort,
			"description": p.Description, "rates": p.Rates, "current": p.Current, "quote": quoteDTO(p.Quote),
			"unavailable": p.Unavailable,
		}
	}
	return map[string]any{"open": ov.Open, "max_periods": ov.MaxPeriods, "current": ov.Current, "plans": plans}
}

func quoteDTO(q *growth.GroupQuote) any {
	if q == nil {
		return nil
	}
	return map[string]any{
		"kind": q.Kind, "kind_name": model.GroupOrderKindName(q.Kind), "group_id": q.GroupID, "periods": q.Periods,
		"unit_price": q.UnitPrice, "duration_days": q.DurationDays, "total": q.Total, "credit": q.Credit, "amount": q.Amount,
		"expire_before": q.ExpireBefore, "expire_after": q.ExpireAfter,
	}
}

// groupQuote GET /group/quote?group_id=&periods=：购买报价（不落库）。
func (h *handler) groupQuote(w http.ResponseWriter, r *http.Request) {
	gid := httpx.QueryInt64(r, "group_id", 0)
	periods, err := queryInt(r, "periods")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if periods == 0 {
		periods = 1
	}
	q, err := h.a.Growth.QuoteGroup(r.Context(), auth.MerchantID(r.Context()), gid, periods)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, quoteDTO(q))
}

// groupBuy POST /group/buy：用余额购买 / 续费 / 更换用户组（二次验证登录密码；request_id 幂等）。
func (h *handler) groupBuy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		GroupID   int64  `json:"group_id"`
		Periods   int    `json:"periods"`
		RequestID string `json:"request_id"`
		Password  string `json:"password"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ctx := r.Context()
	m := current(r)
	var v httpx.Validator
	v.Check(in.GroupID > 0, "请选择用户组").Check(in.Periods > 0, "购买数量不正确").Required("请求编号", in.RequestID)
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	// 先报价：不可购买、余额不足等情况不消耗二次验证次数
	q, err := h.a.Growth.QuoteGroup(ctx, m.ID, in.GroupID, in.Periods)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if m.Balance < q.Amount {
		httpx.Fail(w, r, model.ErrInsufficientBalance.WithMsg("余额不足（需要 %s 元）", q.Amount))
		return
	}
	if err := h.a.Account.Reauth(ctx, m.ID, in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	o, replayed, err := h.a.Growth.BuyGroup(ctx, growth.GroupBuyInput{
		MerchantID: m.ID, GroupID: in.GroupID, Periods: in.Periods, RequestID: strings.TrimSpace(in.RequestID), IP: httpx.ClientIP(r),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	d := toGroupOrder(o)
	d.Replayed = replayed
	httpx.OK(w, d)
}

type groupOrderDTO struct {
	OrderNo      string       `json:"order_no"`
	Kind         int16        `json:"kind"` // 1 购买 2 续费 3 更换 4 到期回落
	KindName     string       `json:"kind_name"`
	GroupID      int64        `json:"group_id"`
	GroupName    string       `json:"group_name"`
	FromGroupID  int64        `json:"from_group_id"`
	Periods      int          `json:"periods"`
	UnitPrice    money.Amount `json:"unit_price"`
	DurationDays int          `json:"duration_days"`
	Credit       money.Amount `json:"credit"`
	Amount       money.Amount `json:"amount"`
	ExpireBefore *time.Time   `json:"expire_before"`
	ExpireAfter  *time.Time   `json:"expire_after"`
	CreatedAt    time.Time    `json:"created_at"`
	Replayed     bool         `json:"replayed"` // 仅购买接口有意义：true 表示重复提交
}

func toGroupOrder(o *model.GroupOrder) groupOrderDTO {
	return groupOrderDTO{
		OrderNo: o.OrderNo, Kind: o.Kind, KindName: model.GroupOrderKindName(o.Kind), GroupID: o.GroupID, GroupName: o.GroupName,
		FromGroupID: o.FromGroupID, Periods: o.Periods, UnitPrice: o.UnitPrice, DurationDays: o.DurationDays, Credit: o.Credit,
		Amount: o.Amount, ExpireBefore: o.ExpireBefore, ExpireAfter: o.ExpireAfter, CreatedAt: o.CreatedAt,
	}
}

// groupOrderList GET /group/orders：本商户的购买记录。参数：kind。
func (h *handler) groupOrderList(w http.ResponseWriter, r *http.Request) {
	f := store.GroupOrderFilter{MerchantID: auth.MerchantID(r.Context())}
	var err error
	if f.Kind, err = queryInt16(r, "kind"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	list, total, err := store.GroupOrderList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]groupOrderDTO, len(list))
	for i := range list {
		items[i] = toGroupOrder(&list[i])
	}
	httpx.Paged(w, items, total, p)
}

// ---------------------------------------------------------------- 保证金

// depositView GET /deposit：保证金状态。
func (h *handler) depositView(w http.ResponseWriter, r *http.Request) {
	m := current(r)
	v, err := h.a.Growth.Deposit(r.Context(), m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	gates, err := h.a.Growth.Gates(r.Context(), m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{
		"open": v.Open, "required": v.Required, "balance": v.Balance, "shortfall": v.Shortfall, "rate_bp": v.RateBP,
		"available_balance": m.Balance, "restricted": gatesDTO(gates), "has_password": m.PasswordHash != "",
	})
}

// gatesDTO 把门禁记录换成前端提示：被系统关掉的功能与原因。
func gatesDTO(gates []model.MerchantGate) []map[string]any {
	names := map[int16]string{model.GatePay: "pay", model.GateSettle: "settle", model.GateTransfer: "transfer"}
	out := make([]map[string]any, 0, len(gates))
	for _, g := range gates {
		out = append(out, map[string]any{"feature": names[g.Kind], "reasons": strings.Split(g.Reason, ","), "since": g.CreatedAt})
	}
	return out
}

type depositRecordDTO struct {
	ID            int64        `json:"id"`
	Direction     int16        `json:"direction"` // 1 增加 2 减少
	Amount        money.Amount `json:"amount"`
	BalanceBefore money.Amount `json:"balance_before"`
	BalanceAfter  money.Amount `json:"balance_after"`
	BizType       string       `json:"biz_type"`
	BizTypeName   string       `json:"biz_type_name"`
	TradeNo       string       `json:"trade_no"`
	Remark        string       `json:"remark"`
	CreatedAt     time.Time    `json:"created_at"`
}

func toDepositRecord(d *model.DepositRecord) depositRecordDTO {
	return depositRecordDTO{
		ID: d.ID, Direction: d.Direction, Amount: d.Amount, BalanceBefore: d.BalanceBefore, BalanceAfter: d.BalanceAfter,
		BizType: d.BizType, BizTypeName: model.DepositBizName(d.BizType), TradeNo: d.TradeNo, Remark: d.Remark, CreatedAt: d.CreatedAt,
	}
}

// depositRecordList GET /deposit/records：保证金流水。参数：biz_type、trade_no、created_from、created_to。
func (h *handler) depositRecordList(w http.ResponseWriter, r *http.Request) {
	f := store.DepositRecordFilter{MerchantID: auth.MerchantID(r.Context()), BizType: httpx.QueryString(r, "biz_type")}
	if f.BizType != "" && model.DepositBizName(f.BizType) == f.BizType {
		httpx.Fail(w, r, model.BadRequest("参数 biz_type 不正确"))
		return
	}
	var err error
	if f.TradeNo, err = queryNo(r, "trade_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = queryTimeRange(r, "created_from", "created_to"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	list, total, err := store.DepositRecordList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]depositRecordDTO, len(list))
	for i := range list {
		items[i] = toDepositRecord(&list[i])
	}
	httpx.Paged(w, items, total, p)
}

// depositPay POST /deposit/pay：从余额缴纳保证金（二次验证登录密码；request_id 幂等）。
func (h *handler) depositPay(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Amount    money.Amount `json:"amount"`
		RequestID string       `json:"request_id"`
		Password  string       `json:"password"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ctx := r.Context()
	m := current(r)
	var v httpx.Validator
	v.Check(in.Amount > 0 && in.Amount <= money.MaxAmount, "缴纳金额不正确").Required("请求编号", in.RequestID)
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	dv, err := h.a.Growth.Deposit(ctx, m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !dv.Open {
		httpx.Fail(w, r, model.ErrFeatureClosed.WithMsg("保证金功能暂未开放"))
		return
	}
	if err := h.a.Account.Reauth(ctx, m.ID, in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rec, replayed, err := h.a.Growth.PayDeposit(ctx, growth.DepositPayInput{
		MerchantID: m.ID, Amount: in.Amount, RequestID: strings.TrimSpace(in.RequestID), IP: httpx.ClientIP(r),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"record": toDepositRecord(rec), "replayed": replayed})
}

// ---------------------------------------------------------------- 邀请返利

// inviteOverview GET /invite：推广码、邀请链接、规则与统计。
func (h *handler) inviteOverview(w http.ResponseWriter, r *http.Request) {
	ov, err := h.a.Growth.InviteOverview(r.Context(), auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, ov)
}

// inviteeList GET /invite/invitees：我邀请的商户（账号遮挡）。
func (h *handler) inviteeList(w http.ResponseWriter, r *http.Request) {
	mid := auth.MerchantID(r.Context())
	p := httpx.ParsePage(r)
	rows, total, err := store.InviteeList(r.Context(), h.a.Pool, store.InviteeFilter{InviterID: mid}, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]map[string]any, len(rows))
	for i, row := range rows {
		items[i] = map[string]any{
			"id": row.ID, "account": growth.MaskAccount(row.Email, row.Phone), "status": row.Status,
			"registered_at": row.CreatedAt, "bound_at": row.BoundAt, "rebate_total": row.RebateTotal,
		}
	}
	httpx.Paged(w, items, total, p)
}

// rebateList GET /invite/rebates：我获得的返利明细。参数：kind、status、created_from、created_to。
// 不返回被邀请商户的订单号与订单金额（属于对方的经营数据）。
func (h *handler) rebateList(w http.ResponseWriter, r *http.Request) {
	f := store.InviteRebateFilter{InviterID: auth.MerchantID(r.Context())}
	var err error
	if f.Kind, err = queryInt16(r, "kind"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Status, err = queryInt16(r, "status"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = queryTimeRange(r, "created_from", "created_to"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	list, total, err := store.InviteRebateList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sums, err := store.InviteRebateSum(r.Context(), h.a.Pool, f)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]map[string]any, len(list))
	for i := range list {
		rb := &list[i]
		items[i] = map[string]any{
			"id": rb.ID, "invitee_id": rb.InviteeID, "kind": rb.Kind, "kind_name": model.RebateKindName(rb.Kind),
			"rate_bp": rb.RateBP, "amount": rb.Amount, "reversed": rb.Reversed, "net": rb.Net(), "status": rb.Status,
			"status_name": model.RebateStatusName(rb.Status), "settle_at": rb.SettleAt, "settled_at": rb.SettledAt,
			"created_at": rb.CreatedAt,
		}
	}
	pagedWith(w, items, total, p, map[string]any{"summary": sums})
}

// inviteCodeList GET /invite/codes：我名下的一次性注册邀请码。
func (h *handler) inviteCodeList(w http.ResponseWriter, r *http.Request) {
	p := httpx.ParsePage(r)
	list, total, err := h.a.Growth.InviteCodes(r.Context(), auth.MerchantID(r.Context()), p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]map[string]any, len(list))
	for i, c := range list {
		items[i] = map[string]any{"id": c.ID, "code": c.Code, "status": c.Status, "used": c.Status != model.InviteUnused,
			"created_at": c.CreatedAt, "used_at": c.UsedAt}
	}
	httpx.Paged(w, items, total, p)
}

// inviteCodeCreate POST /invite/codes：生成一个邀请码（受配额限制）。
func (h *handler) inviteCodeCreate(w http.ResponseWriter, r *http.Request) {
	ic, err := h.a.Growth.CreateInviteCode(r.Context(), auth.MerchantID(r.Context()), httpx.ClientIP(r))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"id": ic.ID, "code": ic.Code, "status": ic.Status, "used": false, "created_at": ic.CreatedAt, "used_at": nil})
}

// inviteCodeDelete DELETE /invite/codes/{id}：删除未使用的邀请码；不属于自己或已使用的返回 404。
func (h *handler) inviteCodeDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	if id <= 0 {
		httpx.Fail(w, r, model.NotFound("邀请码不存在或已被使用"))
		return
	}
	if err := h.a.Growth.DeleteInviteCode(r.Context(), auth.MerchantID(r.Context()), id, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, nil)
}

// ---------------------------------------------------------------- 实名认证

type realnameDTO struct {
	ID         int64      `json:"id"`
	Kind       int16      `json:"kind"` // 1 个人 2 企业 9 后台豁免
	KindName   string     `json:"kind_name"`
	Name       string     `json:"name"`
	IDType     int16      `json:"id_type"`
	IDNoMask   string     `json:"id_no_mask"`
	CorpName   string     `json:"corp_name"`
	CorpNoMask string     `json:"corp_no_mask"`
	Status     int16      `json:"status"` // 0 待审核 1 已通过 2 已驳回 3 已撤回 4 已失效
	StatusName string     `json:"status_name"`
	Reason     string     `json:"reason"` // 驳回 / 撤销原因
	CreatedAt  time.Time  `json:"created_at"`
	ReviewedAt *time.Time `json:"reviewed_at"`
}

func toRealname(a *model.RealnameApplication) *realnameDTO {
	if a == nil {
		return nil
	}
	d := &realnameDTO{
		ID: a.ID, Kind: a.Kind, KindName: model.RealnameKindName(a.Kind), Name: a.Name, IDType: a.IDType, IDNoMask: a.IDNoMask,
		CorpName: a.CorpName, CorpNoMask: a.CorpNoMask, Status: a.Status, StatusName: model.RealnameStatusName(a.Status),
		Reason: a.Reason, CreatedAt: a.CreatedAt, ReviewedAt: a.ReviewedAt,
	}
	if a.Kind == model.RealnameExempt {
		d.Reason = "" // 豁免原因是后台内部备注
	}
	return d
}

// realnameView GET /realname：实名状态、当前生效的实名、最近一次申请、被限制的功能。
func (h *handler) realnameView(w http.ResponseWriter, r *http.Request) {
	st, err := h.a.Growth.RealnameState(r.Context(), auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{
		"open": st.Open, "corp_open": st.CorpOpen, "require_pay": st.RequirePay, "require_settle": st.RequireSettle,
		"verified": st.Verified, "current": toRealname(st.Current), "latest": toRealname(st.Latest),
		"restricted": gatesDTO(st.Gates), "has_password": current(r).PasswordHash != "",
	})
}

// realnameSubmit POST /realname：提交实名资料（二次验证登录密码）。
func (h *handler) realnameSubmit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind     int16  `json:"kind"`
		Name     string `json:"name"`
		IDType   int16  `json:"id_type"`
		IDNo     string `json:"id_no"`
		CorpName string `json:"corp_name"`
		CorpNo   string `json:"corp_no"`
		Password string `json:"password"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ctx := r.Context()
	m := current(r)
	var v httpx.Validator
	v.In("认证类型", in.Kind, model.RealnamePersonal, model.RealnameCorp).Required("姓名", in.Name).Required("证件号码", in.IDNo).
		MaxLen("证件号码", in.IDNo, 64).MaxLen("统一社会信用代码", in.CorpNo, 64)
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Account.Reauth(ctx, m.ID, in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := h.a.Growth.SubmitRealname(ctx, growth.RealnameInput{
		MerchantID: m.ID, Kind: in.Kind, Name: in.Name, IDType: in.IDType, IDNo: in.IDNo,
		CorpName: in.CorpName, CorpNo: in.CorpNo, IP: httpx.ClientIP(r),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, toRealname(a))
}

// realnameWithdraw POST /realname/withdraw：撤回待审核的申请。
func (h *handler) realnameWithdraw(w http.ResponseWriter, r *http.Request) {
	if err := h.a.Growth.WithdrawRealname(r.Context(), auth.MerchantID(r.Context()), httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, nil)
}
