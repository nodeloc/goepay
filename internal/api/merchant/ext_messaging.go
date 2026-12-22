package merchant

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/notice"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 账户与触达：手机号绑定、消息通知（接收地址、订阅、投递记录）。第三方快捷登录见 ext_oauth.go。

// 审计动作名。
const (
	actNoticeReceiver     = "merchant.notice.receiver"     // 新增 / 修改 / 删除接收地址（detail.op）
	actNoticeSubscription = "merchant.notice.subscription" // 修改订阅
)

// mountMessagingAuth 注册 /auth 之下的账户与触达路由（未登录可访问）。
func (h *handler) mountMessagingAuth(r chi.Router) {
	h.mountOAuthAuth(r)
}

// mountMessaging 注册已登录商户的账户与触达路由。
func (h *handler) mountMessaging(r chi.Router) {
	h.mountOAuthAccount(r)

	// 手机号
	r.Get("/account/phone", h.phoneInfo)
	r.With(h.limit("sensitive", 30, time.Minute)).Post("/account/phone", h.phoneChange)

	// 消息通知
	r.Get("/notice/config", h.noticeConfig)
	r.Get("/notice/receivers", h.noticeReceivers)
	r.Group(func(r chi.Router) {
		r.Use(h.limit("notice-edit", 60, time.Minute))
		r.Post("/notice/receivers", h.noticeReceiverCreate)
		r.Put("/notice/receivers/{id}", h.noticeReceiverUpdate)
		r.Delete("/notice/receivers/{id}", h.noticeReceiverDelete)
		r.Put("/notice/subscriptions/{event}", h.noticeSubscriptionSave)
		r.Post("/notice/deliveries/{id}/resend", h.noticeResend)
	})
	r.With(h.limit("notice-test", 10, time.Minute)).Post("/notice/receivers/{id}/test", h.noticeReceiverTest)
	r.Get("/notice/subscriptions", h.noticeSubscriptions)
	r.Get("/notice/deliveries", h.noticeDeliveries)
}

// ---------------------------------------------------------------- 手机号

// phoneInfo GET /account/phone：当前手机号及其验证状态、短信功能是否可用。
func (h *handler) phoneInfo(w http.ResponseWriter, r *http.Request) {
	m := current(r)
	ctx := r.Context()
	httpx.OK(w, map[string]any{
		"phone":          m.Phone,
		"phone_verified": h.a.Account.PhoneVerified(ctx, m),
		"sms_ready":      h.a.Account.SMSReady(ctx),
		"sms_login_open": h.a.Account.SMSReady(ctx) && h.a.Conf.GetBool(ctx, sysconf.KeySMSLoginOpen),
	})
}

type phoneChangeReq struct {
	Phone    string `json:"phone"`
	SMSCode  string `json:"sms_code"`
	Password string `json:"password"`
}

// phoneChange POST /account/phone：绑定 / 更换 / 验证手机号（登录密码 + 发往该号码的 scene=bind 短信验证码）。
// 成功后该商户的其它会话被下线。
func (h *handler) phoneChange(w http.ResponseWriter, r *http.Request) {
	var in phoneChangeReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	id := auth.MerchantID(r.Context())
	err := h.a.Account.ChangePhone(r.Context(), id, account.ChangePhoneInput{
		Phone: in.Phone, SMSCode: in.SMSCode, Password: in.Password, IP: httpx.ClientIP(r),
		KeepToken: auth.TokenFromRequest(r, auth.KindMerchant),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	phone := strings.TrimSpace(in.Phone)
	httpx.OK(w, map[string]any{"phone": phone, "phone_verified": true})
}

// ---------------------------------------------------------------- 消息通知

// noticeConfig GET /notice/config：可用渠道、可订阅事件（含模板变量与参数定义）、接收地址上限。
func (h *handler) noticeConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	kinds := h.a.Notice.MerchantKinds(ctx)
	if kinds == nil {
		kinds = []notice.KindInfo{}
	}
	httpx.OK(w, map[string]any{
		"open":           h.a.Notice.Open(ctx),
		"kinds":          kinds,
		"events":         notice.Events(notice.ScopeMerchant),
		"receiver_limit": h.a.Conf.GetInt(ctx, sysconf.KeyNoticeReceiverLimit),
		"max_attempts":   notice.MaxAttempts,
	})
}

func (h *handler) noticeReceivers(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Notice.Receivers(r.Context(), auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": list})
}

// noticeReceiverReq 新增 / 修改接收地址的请求体：接收地址决定订单、结算等通知发往哪里（Webhook 可指向任意外部
// 地址），属于敏感配置，与结算账号一样要二次验证登录密码——被盗用的会话不能悄悄加一个外发地址。
type noticeReceiverReq struct {
	notice.ReceiverInput
	Password string `json:"password"`
}

// noticeReceiverCreate POST /notice/receivers：新增接收地址（二次验证登录密码）。
func (h *handler) noticeReceiverCreate(w http.ResponseWriter, r *http.Request) {
	var in noticeReceiverReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Account.Reauth(r.Context(), auth.MerchantID(r.Context()), in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	v, err := h.a.Notice.CreateReceiver(r.Context(), auth.MerchantID(r.Context()), in.ReceiverInput)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, actNoticeReceiver, strconv.FormatInt(v.ID, 10), map[string]any{"op": "create", "kind": v.Kind, "hint": v.Hint})
	httpx.OK(w, v)
}

// noticeReceiverUpdate PUT /notice/receivers/{id}：修改接收地址（二次验证登录密码；改名、启停也要，规则保持简单）。
func (h *handler) noticeReceiverUpdate(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	if id == 0 {
		httpx.Fail(w, r, model.NotFound("接收地址不存在"))
		return
	}
	var in noticeReceiverReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Account.Reauth(r.Context(), auth.MerchantID(r.Context()), in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	v, err := h.a.Notice.UpdateReceiver(r.Context(), auth.MerchantID(r.Context()), id, in.ReceiverInput)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, actNoticeReceiver, strconv.FormatInt(id, 10), map[string]any{"op": "update", "kind": v.Kind, "hint": v.Hint, "status": v.Status})
	httpx.OK(w, v)
}

// noticeReceiverDelete DELETE /notice/receivers/{id} {password}：删除接收地址（二次验证登录密码：
// 否则被盗用的会话可以先关掉提醒，再做别的事）。
func (h *handler) noticeReceiverDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	if id == 0 {
		httpx.Fail(w, r, model.NotFound("接收地址不存在"))
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Account.Reauth(r.Context(), auth.MerchantID(r.Context()), in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Notice.DeleteReceiver(r.Context(), auth.MerchantID(r.Context()), id); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, actNoticeReceiver, strconv.FormatInt(id, 10), map[string]any{"op": "delete"})
	httpx.OK(w, nil)
}

func (h *handler) noticeReceiverTest(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	if id == 0 {
		httpx.Fail(w, r, model.NotFound("接收地址不存在"))
		return
	}
	res, err := h.a.Notice.TestReceiver(r.Context(), auth.MerchantID(r.Context()), id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, res)
}

func (h *handler) noticeSubscriptions(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Notice.Subscriptions(r.Context(), auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": list})
}

// subscriptionReq 保存订阅的请求体。
type subscriptionReq struct {
	notice.SubscriptionInput
	Password string `json:"password"`
}

// subscriptionEnabled 判断商户当前是否已启用某事件的订阅。
func (h *handler) subscriptionEnabled(r *http.Request, event string) (bool, error) {
	list, err := h.a.Notice.Subscriptions(r.Context(), auth.MerchantID(r.Context()))
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(list, func(v notice.SubscriptionView) bool { return v.Event == event && v.Enabled }), nil
}

// noticeSubscriptionSave PUT /notice/subscriptions/{event}：保存订阅。
// 修改已启用的订阅要二次验证登录密码：停用、去掉接收地址、调高触发门槛都会让主人收不到提醒，规则统一、不逐项区分；
// 新启用一个订阅不需要（接收地址本身在添加时已验证过密码）。
func (h *handler) noticeSubscriptionSave(w http.ResponseWriter, r *http.Request) {
	var in subscriptionReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	event := chi.URLParam(r, "event")
	enabled, err := h.subscriptionEnabled(r, event)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if enabled {
		if err := h.a.Account.Reauth(r.Context(), auth.MerchantID(r.Context()), in.Password, httpx.ClientIP(r)); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}
	v, err := h.a.Notice.SaveSubscription(r.Context(), auth.MerchantID(r.Context()), event, in.SubscriptionInput)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, actNoticeSubscription, event, map[string]any{"enabled": v.Enabled, "receiver_ids": v.ReceiverIDs, "params": v.Params})
	httpx.OK(w, v)
}

// deliveryDTO 是商户看到的投递记录。
type deliveryDTO struct {
	ID         int64      `json:"id"`
	Event      string     `json:"event"`
	EventTitle string     `json:"event_title"`
	ReceiverID int64      `json:"receiver_id"`
	Kind       string     `json:"kind"`
	Title      string     `json:"title"`
	Content    string     `json:"content"`
	Status     int16      `json:"status"`
	Attempts   int        `json:"attempts"`
	NextAt     *time.Time `json:"next_at"`
	LastAt     *time.Time `json:"last_at"`
	LastError  string     `json:"last_error"`
	CreatedAt  time.Time  `json:"created_at"`
}

func toDelivery(d *model.NoticeDelivery) deliveryDTO {
	out := deliveryDTO{
		ID: d.ID, Event: d.Event, EventTitle: noticeEventTitle(d.Event), ReceiverID: d.ReceiverID, Kind: d.Kind,
		Title: d.Title, Content: d.Content, Status: d.Status, Attempts: d.Attempts, LastAt: d.LastAt,
		LastError: d.LastError, CreatedAt: d.CreatedAt,
	}
	if d.Status == model.NoticePending {
		at := d.NextAt
		out.NextAt = &at
	}
	return out
}

func noticeEventTitle(key string) string {
	if key == "test" {
		return "测试消息"
	}
	if def := notice.Event(key); def != nil {
		return def.Title
	}
	return key
}

// noticeDeliveries GET /notice/deliveries：本商户的投递记录（默认最近 30 天）。
func (h *handler) noticeDeliveries(w http.ResponseWriter, r *http.Request) {
	mid := auth.MerchantID(r.Context())
	f := store.NoticeDeliveryFilter{MerchantID: &mid, Event: httpx.QueryString(r, "event"), Kind: httpx.QueryString(r, "kind")}
	var err error
	if f.Status, err = queryInt16(r, "status"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	tr, err := queryTimeRange(r, "created_from", "created_to")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = boundedRange(tr, h.a.Now(), false); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	items, total, err := h.a.Notice.Deliveries(r.Context(), f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := make([]deliveryDTO, len(items))
	for i := range items {
		out[i] = toDelivery(&items[i])
	}
	httpx.Paged(w, out, total, p)
}

// noticeResend POST /notice/deliveries/{id}/resend：把已结束的投递重新排队（测试发送的记录不可重发）。
func (h *handler) noticeResend(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	if id == 0 {
		httpx.Fail(w, r, model.NotFound("投递记录不存在"))
		return
	}
	mid := auth.MerchantID(r.Context())
	if err := h.a.Notice.Resend(r.Context(), id, &mid); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, nil)
}
