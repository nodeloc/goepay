package merchant

import (
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/profitshare"
	"github.com/nodeloc/goepay/internal/store"
)

// 分账（第二批扩展）：商户查看自己订单的分账记录；系统允许时管理自己的分账接收方
// （新增 / 修改需要验证登录密码，分账金额由商户自己承担）。接收方账号只输出掩码。

// mountProfitShare 注册分账路由（r 是已登录的路由组）。
func (h *handler) mountProfitShare(r chi.Router) {
	r.Get("/profit-share/config", h.psConfig)
	r.Get("/profit-share/orders", h.psOrders)
	r.Get("/profit-share/orders/{share_no}", h.psOrder)
	r.Get("/profit-share/receivers", h.psReceivers)
	r.Get("/profit-share/receivers/{id}", h.psReceiver)
	r.Group(func(r chi.Router) {
		r.Use(h.limit("profitshare", 30, time.Minute))
		r.Post("/profit-share/receivers", h.psReceiverCreate)
		r.Put("/profit-share/receivers/{id}", h.psReceiverUpdate)
		r.Delete("/profit-share/receivers/{id}", h.psReceiverDelete)
	})
}

// ---------------------------------------------------------------- DTO

type psItemDTO struct {
	ReceiverID      int64        `json:"receiver_id"`
	Owner           int16        `json:"owner"` // 0 平台配置 1 自己配置
	OwnerText       string       `json:"owner_text"`
	Bearer          int16        `json:"bearer"` // 0 平台承担 1 商户承担
	BearerText      string       `json:"bearer_text"`
	AccountType     string       `json:"account_type"`
	AccountTypeText string       `json:"account_type_text"`
	AccountMask     string       `json:"account_mask"`
	NameMask        string       `json:"name_mask"`
	Rate            money.BP     `json:"rate"`
	Amount          money.Amount `json:"amount"`
	Reserved        money.Amount `json:"reserved"` // 已从余额预扣、尚未分出也未退回的金额
	Returned        money.Amount `json:"returned"`
	Status          int16        `json:"status"`
	StatusText      string       `json:"status_text"`
	ErrMsg          string       `json:"err_msg"`
}

type psReturnDTO struct {
	ReturnNo   string       `json:"return_no"`
	Amount     money.Amount `json:"amount"`
	Status     int16        `json:"status"`
	StatusText string       `json:"status_text"`
	SourceText string       `json:"source_text"`
	ErrMsg     string       `json:"err_msg"`
	CreatedAt  time.Time    `json:"created_at"`
	FinishedAt *time.Time   `json:"finished_at"`
}

// psOrderDTO 是商户可见的分账单（不含上游单号、操作人、内部重试次数等）。
type psOrderDTO struct {
	ShareNo          string        `json:"share_no"`
	TradeNo          string        `json:"trade_no"`
	SubChannelID     int64         `json:"sub_channel_id"`
	OrderAmount      money.Amount  `json:"order_amount"`
	Amount           money.Amount  `json:"amount"`
	Reserved         money.Amount  `json:"reserved"`
	Returned         money.Amount  `json:"returned"`
	Status           int16         `json:"status"`
	StatusText       string        `json:"status_text"`
	FinishStatus     int16         `json:"finish_status"`
	FinishStatusText string        `json:"finish_status_text"`
	ErrMsg           string        `json:"err_msg"`
	DueAt            time.Time     `json:"due_at"`
	FinishedAt       *time.Time    `json:"finished_at"`
	CreatedAt        time.Time     `json:"created_at"`
	Items            []psItemDTO   `json:"items"`
	Returns          []psReturnDTO `json:"returns,omitempty"`
}

func toPSOrder(v *profitshare.OrderView) psOrderDTO {
	d := psOrderDTO{
		ShareNo: v.ShareNo, TradeNo: v.TradeNo, SubChannelID: v.SubChannelID, OrderAmount: v.OrderAmount, Amount: v.Amount,
		Reserved: v.Reserved, Returned: v.Returned, Status: v.Status, StatusText: v.StatusText, FinishStatus: v.FinishStatus,
		FinishStatusText: v.FinishStatusText, ErrMsg: v.ErrMsg, DueAt: v.DueAt, FinishedAt: v.FinishedAt, CreatedAt: v.CreatedAt,
		Items: make([]psItemDTO, 0, len(v.Items)),
	}
	for _, it := range v.Items {
		d.Items = append(d.Items, psItemDTO{
			ReceiverID: it.ReceiverID, Owner: it.Owner, OwnerText: it.OwnerText, Bearer: it.Bearer, BearerText: it.BearerText,
			AccountType: it.AccountType, AccountTypeText: it.AccountTypeText, AccountMask: it.AccountMask, NameMask: it.NameMask,
			Rate: it.RateBP, Amount: it.Amount, Reserved: it.Reserved, Returned: it.Returned, Status: it.Status,
			StatusText: it.StatusText, ErrMsg: it.ErrMsg,
		})
	}
	if v.Returns != nil {
		d.Returns = make([]psReturnDTO, 0, len(v.Returns))
		for _, r := range v.Returns {
			d.Returns = append(d.Returns, psReturnDTO{
				ReturnNo: r.ReturnNo, Amount: r.Amount, Status: r.Status, StatusText: r.StatusText, SourceText: r.SourceText,
				ErrMsg: r.ErrMsg, CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt,
			})
		}
	}
	return d
}

// psReceiverDTO 是商户可见的接收方。
type psReceiverDTO struct {
	ID              int64        `json:"id"`
	ChannelID       int64        `json:"channel_id"`
	ChannelName     string       `json:"channel_name"`
	SubChannelID    int64        `json:"sub_channel_id"`
	AccountType     string       `json:"account_type"`
	AccountTypeText string       `json:"account_type_text"`
	AccountMask     string       `json:"account_mask"`
	NameMask        string       `json:"name_mask"`
	Relation        string       `json:"relation"`
	Rate            money.BP     `json:"rate"`
	MinAmount       money.Amount `json:"min_amount"`
	Status          int16        `json:"status"`
	StatusText      string       `json:"status_text"`
	Remark          string       `json:"remark"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

func (h *handler) toPSReceiver(rv *model.PSReceiver, names map[int64]string) psReceiverDTO {
	v := h.a.ProfitShare.ViewReceiver(rv)
	return psReceiverDTO{
		ID: rv.ID, ChannelID: rv.ChannelID, ChannelName: names[rv.ChannelID], SubChannelID: rv.SubChannelID,
		AccountType: rv.AccountType, AccountTypeText: v.AccountTypeText, AccountMask: rv.AccountMask, NameMask: v.NameMask,
		Relation: rv.Relation, Rate: rv.RateBP, MinAmount: rv.MinAmount, Status: rv.Status, StatusText: v.StatusText,
		Remark: rv.Remark, CreatedAt: rv.CreatedAt, UpdatedAt: rv.UpdatedAt,
	}
}

// ---------------------------------------------------------------- 配置

type psChannelDTO struct {
	ID           int64    `json:"id"`
	Name         string   `json:"name"`
	PayTypeName  string   `json:"pay_type_name"`
	MaxRate      money.BP `json:"max_rate"`
	AccountTypes []option `json:"account_types"`
}

// psChannels 返回开启了分账的通道（商户配置接收方时可选）及其名称表。
func (h *handler) psChannels(r *http.Request) ([]psChannelDTO, map[int64]string, error) {
	chs, err := store.ChannelsAll(r.Context(), h.a.Pool)
	if err != nil {
		return nil, nil, err
	}
	ptByID, _, err := h.payTypes(r.Context())
	if err != nil {
		return nil, nil, err
	}
	names := make(map[int64]string, len(chs))
	out := []psChannelDTO{}
	for _, c := range chs {
		names[c.ID] = c.Name
		if !c.ProfitSharing || c.Status != model.StatusOn {
			continue
		}
		p, ok := channel.Get(c.Plugin)
		if !ok {
			continue
		}
		if _, ok := p.(channel.ProfitSharer); !ok {
			continue
		}
		d := psChannelDTO{ID: c.ID, Name: c.Name, PayTypeName: ptByID[c.PayTypeID].ShowName, MaxRate: h.a.ProfitShare.MaxRate(r.Context(), c.Plugin)}
		for _, t := range profitshare.AccountTypes(c.Plugin) {
			d.AccountTypes = append(d.AccountTypes, option{Value: t, Label: profitshare.AccountTypeName(t)})
		}
		out = append(out, d)
	}
	return out, names, nil
}

// psConfig GET /profit-share/config：是否允许自行配置接收方，以及可选的通道。
func (h *handler) psConfig(w http.ResponseWriter, r *http.Request) {
	open := h.a.ProfitShare.MerchantReceiversOpen(r.Context())
	chs := []psChannelDTO{}
	if open {
		var err error
		if chs, _, err = h.psChannels(r); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}
	httpx.OK(w, map[string]any{"receiver_open": open, "channels": chs})
}

// ---------------------------------------------------------------- 分账单

// psOrders GET /profit-share/orders：自己订单的分账记录。参数：share_no、trade_no、status、created_from、created_to、page、page_size。
// 响应附带 summary（count / amount / success_count / success_amount / returned_amount / failed_count / pending_count）。
func (h *handler) psOrders(w http.ResponseWriter, r *http.Request) {
	f := store.PSOrderFilter{MerchantID: auth.MerchantID(r.Context())}
	var err error
	if f.ShareNo, err = queryNo(r, "share_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.TradeNo, err = queryNo(r, "trade_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Status, err = queryInt16(r, "status"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	tr, err := queryTimeRange(r, "created_from", "created_to")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = boundedRange(tr, h.a.Now(), f.ShareNo != "" || f.TradeNo != ""); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	list, total, err := h.a.ProfitShare.ListOrders(r.Context(), f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sum, err := h.a.ProfitShare.Summary(r.Context(), f)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]psOrderDTO, 0, len(list))
	for i := range list {
		items = append(items, toPSOrder(&list[i]))
	}
	pp := p.Normalize()
	httpx.OK(w, map[string]any{"items": items, "total": total, "page": pp.Page, "page_size": pp.Size, "summary": sum})
}

// psOrder GET /profit-share/orders/{share_no}：详情（含明细与回退记录）。
func (h *handler) psOrder(w http.ResponseWriter, r *http.Request) {
	no := chi.URLParam(r, "share_no")
	if !validNo(no) {
		httpx.Fail(w, r, model.NotFound("分账单不存在"))
		return
	}
	v, err := h.a.ProfitShare.GetOrder(r.Context(), no, auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, toPSOrder(&v))
}

// ---------------------------------------------------------------- 接收方

// psReceivers GET /profit-share/receivers：自己配置的接收方（全部，不分页）。
func (h *handler) psReceivers(w http.ResponseWriter, r *http.Request) {
	mid := auth.MerchantID(r.Context())
	owner := int16(model.PSOwnerMerchant)
	list, _, err := h.a.ProfitShare.ListReceivers(r.Context(), store.PSReceiverFilter{MerchantID: &mid, Owner: &owner}, store.Page{Page: 1, Size: 100})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	_, names, err := h.psChannels(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]psReceiverDTO, 0, len(list))
	for i := range list {
		items = append(items, h.toPSReceiver(&list[i], names))
	}
	httpx.OK(w, map[string]any{"items": items, "receiver_open": h.a.ProfitShare.MerchantReceiversOpen(r.Context())})
}

func (h *handler) writePSReceiver(w http.ResponseWriter, r *http.Request, rv *model.PSReceiver) {
	_, names, err := h.psChannels(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, h.toPSReceiver(rv, names))
}

// psReceiver GET /profit-share/receivers/{id}
func (h *handler) psReceiver(w http.ResponseWriter, r *http.Request) {
	rv, err := h.a.ProfitShare.GetReceiver(r.Context(), pathID(r, "id"), auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.writePSReceiver(w, r, rv)
}

// psReceiverReq 是商户新增 / 修改接收方的请求体。修改时 channel_id、sub_channel_id、account_type、account、name 被忽略。
type psReceiverReq struct {
	Password     string        `json:"password"`
	ChannelID    int64         `json:"channel_id"`
	SubChannelID int64         `json:"sub_channel_id"`
	AccountType  string        `json:"account_type"`
	Account      string        `json:"account"`
	Name         string        `json:"name"`
	Relation     *string       `json:"relation"`
	Rate         *money.BP     `json:"rate"`
	MinAmount    *money.Amount `json:"min_amount"`
	Status       *int16        `json:"status"`
	Remark       *string       `json:"remark"`
}

func (q *psReceiverReq) input() profitshare.ReceiverInput {
	return profitshare.ReceiverInput{
		ChannelID: q.ChannelID, SubChannelID: q.SubChannelID, AccountType: q.AccountType, Account: q.Account, Name: q.Name,
		Relation: q.Relation, RateBP: q.Rate, MinAmount: q.MinAmount, Status: q.Status, Remark: q.Remark,
	}
}

// psReceiverCreate POST /profit-share/receivers：新增自己的接收方（需登录密码）。
func (h *handler) psReceiverCreate(w http.ResponseWriter, r *http.Request) {
	var in psReceiverReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ctx, mid := r.Context(), auth.MerchantID(r.Context())
	if err := h.a.Account.Reauth(ctx, mid, in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rv, err := h.a.ProfitShare.CreateReceiver(ctx, in.input(), mid)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, "merchant.profitshare.receiver.create", strconv.FormatInt(rv.ID, 10), map[string]any{
		"channel_id": rv.ChannelID, "sub_channel_id": rv.SubChannelID, "account": rv.AccountMask, "rate": rv.RateBP.String(),
	})
	h.writePSReceiver(w, r, rv)
}

// psReceiverUpdate PUT /profit-share/receivers/{id}：修改比例、最低金额、状态、关系、备注（需登录密码）。
func (h *handler) psReceiverUpdate(w http.ResponseWriter, r *http.Request) {
	var in psReceiverReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ctx, mid, id := r.Context(), auth.MerchantID(r.Context()), pathID(r, "id")
	if _, err := h.a.ProfitShare.GetReceiver(ctx, id, mid); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Account.Reauth(ctx, mid, in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rv, err := h.a.ProfitShare.UpdateReceiver(ctx, id, in.input(), mid)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, "merchant.profitshare.receiver.update", strconv.FormatInt(id, 10), map[string]any{
		"rate": rv.RateBP.String(), "min_amount": rv.MinAmount.String(), "status": rv.Status,
	})
	h.writePSReceiver(w, r, rv)
}

// psReceiverDelete DELETE /profit-share/receivers/{id}：删除自己的接收方（之后的订单不再分给它）。
func (h *handler) psReceiverDelete(w http.ResponseWriter, r *http.Request) {
	ctx, mid, id := r.Context(), auth.MerchantID(r.Context()), pathID(r, "id")
	rv, err := h.a.ProfitShare.DeleteReceiver(ctx, id, mid)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, "merchant.profitshare.receiver.delete", strconv.FormatInt(id, 10), map[string]any{"account": rv.AccountMask})
	httpx.OK(w, map[string]any{"id": id})
}
