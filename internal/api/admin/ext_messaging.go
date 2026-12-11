package admin

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/notice"
	"github.com/nodeloc/goepay/internal/service/smssend"
	"github.com/nodeloc/goepay/internal/store"
)

// 账户与触达的后台接口：短信（状态、测试发送、发送记录）、消息通知（平台接收地址与订阅、模板、全部投递记录）。
// 短信服务商、密钥、签名、模板 ID、注册方式、快捷登录与通知的开关都是系统设置项（GET/PUT /settings，分组「短信」
// 「快捷登录」「消息通知」，密钥类设置项按 /settings 的规则加密存储、只回显遮挡值）。第三方账号绑定见 ext_oauth.go。

// 审计动作名。
const (
	actSMSTest            = "sms.test"
	actNoticeReceiver     = "notice.receiver"     // detail.op = create / update / delete
	actNoticeSubscription = "notice.subscription" // 平台订阅
	actNoticeTemplate     = "notice.template"     // detail.op = save / reset
	actNoticeResend       = "notice.resend"
)

// mountMessaging 注册账户与触达的后台路由（在 /admin/api 之下）。
func (h *handler) mountMessaging(r chi.Router) {
	perm := h.a.Auth.RequireAdmin
	h.mountOAuth(r)

	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermMessagingView))
		r.Get("/messaging/sms/status", h.smsStatus)
		r.Get("/messaging/sms/logs", h.smsLogs)
		r.Get("/messaging/notice/config", h.adminNoticeConfig)
		r.Get("/messaging/notice/receivers", h.adminNoticeReceivers)
		r.Get("/messaging/notice/subscriptions", h.adminNoticeSubscriptions)
		r.Get("/messaging/notice/templates", h.adminNoticeTemplates)
		r.Get("/messaging/notice/deliveries", h.adminNoticeDeliveries)
	})
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermMessagingEdit))
		r.With(h.limit("sms-test", 5, time.Minute)).Post("/messaging/sms/test", h.smsTest)
		r.Post("/messaging/notice/receivers", h.adminNoticeReceiverCreate)
		r.Put("/messaging/notice/receivers/{id}", h.adminNoticeReceiverUpdate)
		r.Delete("/messaging/notice/receivers/{id}", h.adminNoticeReceiverDelete)
		r.With(h.limit("notice-test", 20, time.Minute)).Post("/messaging/notice/receivers/{id}/test", h.adminNoticeReceiverTest)
		r.Put("/messaging/notice/subscriptions/{event}", h.adminNoticeSubscriptionSave)
		r.Put("/messaging/notice/templates/{event}", h.adminNoticeTemplateSave)
		r.Delete("/messaging/notice/templates/{event}", h.adminNoticeTemplateReset)
		r.Post("/messaging/notice/templates/{event}/preview", h.adminNoticeTemplatePreview)
		r.With(h.limit("notice-resend", 60, time.Minute)).Post("/messaging/notice/deliveries/{id}/resend", h.adminNoticeResend)
	})
}

// ---------------------------------------------------------------- 短信

// smsStatus GET /messaging/sms/status：当前服务商、是否可发、今日发送量与全站日上限、可选服务商及参数说明。
func (h *handler) smsStatus(w http.ResponseWriter, r *http.Request) {
	httpx.OK(w, h.a.SMS.GetStatus(r.Context()))
}

type smsTestReq struct {
	Phone string `json:"phone"`
	Scene string `json:"scene"`
}

// smsTest POST /messaging/sms/test：{phone, scene?} 用该场景的模板发一条示例验证码短信（123456）。
// 服务商拒绝时同样返回 200，data.status=2、data.error 为服务商给出的原因。
func (h *handler) smsTest(w http.ResponseWriter, r *http.Request) {
	var in smsTestReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	phone := strings.TrimSpace(in.Phone)
	l, err := h.a.SMS.Test(r.Context(), phone, strings.TrimSpace(in.Scene), httpx.ClientIP(r))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actSMSTest, smssend.MaskPhone(phone), map[string]any{"scene": l.Scene, "status": l.Status, "provider": l.Provider})
	httpx.OK(w, l)
}

// smsLogs GET /messaging/sms/logs：短信发送记录。phone 为完整手机号时精确检索（库里只有散列与遮挡值）。
func (h *handler) smsLogs(w http.ResponseWriter, r *http.Request) {
	f := smssend.LogFilter{
		Phone: httpx.QueryString(r, "phone"), Scene: httpx.QueryString(r, "scene"),
		Status: httpx.QueryInt16Ptr(r, "status"), MerchantID: httpx.QueryInt64(r, "merchant_id", 0),
		Created: h.defaultRange(httpx.QueryTimeRange(r, "created_from", "created_to"), 30),
	}
	p := httpx.ParsePage(r)
	items, total, err := h.a.SMS.Logs(r.Context(), f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.Paged(w, items, total, p)
}

// ---------------------------------------------------------------- 消息通知（平台级）

// adminNoticeConfig GET /messaging/notice/config：渠道、全部事件（含商户事件，供模板页使用）、重试次数。
func (h *handler) adminNoticeConfig(w http.ResponseWriter, r *http.Request) {
	httpx.OK(w, map[string]any{
		"open":           h.a.Notice.Open(r.Context()),
		"kinds":          notice.Kinds,
		"merchant_kinds": h.a.Notice.MerchantKinds(r.Context()),
		"events":         notice.Events(""),
		"max_attempts":   notice.MaxAttempts,
	})
}

func (h *handler) adminNoticeReceivers(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Notice.Receivers(r.Context(), 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": list})
}

func (h *handler) adminNoticeReceiverCreate(w http.ResponseWriter, r *http.Request) {
	var in notice.ReceiverInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	v, err := h.a.Notice.CreateReceiver(r.Context(), 0, in)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actNoticeReceiver, idStr(v.ID), map[string]any{"op": "create", "kind": v.Kind, "hint": v.Hint})
	httpx.OK(w, v)
}

func (h *handler) adminNoticeReceiverUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in notice.ReceiverInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	v, err := h.a.Notice.UpdateReceiver(r.Context(), 0, id, in)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actNoticeReceiver, idStr(id), map[string]any{"op": "update", "kind": v.Kind, "hint": v.Hint, "status": v.Status})
	httpx.OK(w, v)
}

func (h *handler) adminNoticeReceiverDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Notice.DeleteReceiver(r.Context(), 0, id); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actNoticeReceiver, idStr(id), map[string]any{"op": "delete"})
	httpx.OK(w, nil)
}

func (h *handler) adminNoticeReceiverTest(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	res, err := h.a.Notice.TestReceiver(r.Context(), 0, id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, res)
}

func (h *handler) adminNoticeSubscriptions(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Notice.Subscriptions(r.Context(), 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": list})
}

func (h *handler) adminNoticeSubscriptionSave(w http.ResponseWriter, r *http.Request) {
	var in notice.SubscriptionInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	event := chi.URLParam(r, "event")
	v, err := h.a.Notice.SaveSubscription(r.Context(), 0, event, in)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actNoticeSubscription, event, map[string]any{"enabled": v.Enabled, "receiver_ids": v.ReceiverIDs, "params": v.Params})
	httpx.OK(w, v)
}

func (h *handler) adminNoticeTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Notice.Templates(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": list})
}

type noticeTemplateReq struct {
	Title   string `json:"title"`
	Content string `json:"content"`
}

func (h *handler) adminNoticeTemplateSave(w http.ResponseWriter, r *http.Request) {
	var in noticeTemplateReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	event := chi.URLParam(r, "event")
	if err := h.a.Notice.SaveTemplate(r.Context(), event, in.Title, in.Content); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actNoticeTemplate, event, map[string]any{"op": "save"})
	httpx.OK(w, nil)
}

func (h *handler) adminNoticeTemplateReset(w http.ResponseWriter, r *http.Request) {
	event := chi.URLParam(r, "event")
	if err := h.a.Notice.ResetTemplate(r.Context(), event); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actNoticeTemplate, event, map[string]any{"op": "reset"})
	httpx.OK(w, nil)
}

// adminNoticeTemplatePreview POST /messaging/notice/templates/{event}/preview：{title?,content?} 用示例数据渲染。
func (h *handler) adminNoticeTemplatePreview(w http.ResponseWriter, r *http.Request) {
	var in noticeTemplateReq
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	title, content, err := h.a.Notice.PreviewTemplate(r.Context(), chi.URLParam(r, "event"), in.Title, in.Content)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]string{"title": title, "content": content})
}

// adminNoticeDeliveries GET /messaging/notice/deliveries：全部投递记录。merchant_id 不传为全部，传 0 为平台级。
func (h *handler) adminNoticeDeliveries(w http.ResponseWriter, r *http.Request) {
	f := store.NoticeDeliveryFilter{
		MerchantID: httpx.QueryInt64Ptr(r, "merchant_id"), Event: httpx.QueryString(r, "event"), Kind: httpx.QueryString(r, "kind"),
		Status: httpx.QueryInt16Ptr(r, "status"), ReceiverID: httpx.QueryInt64(r, "receiver_id", 0),
		Created: h.defaultRange(httpx.QueryTimeRange(r, "created_from", "created_to"), 30),
	}
	p := httpx.ParsePage(r)
	items, total, err := h.a.Notice.Deliveries(r.Context(), f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.Paged(w, items, total, p)
}

func (h *handler) adminNoticeResend(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Notice.Resend(r.Context(), id, nil); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actNoticeResend, idStr(id), nil)
	httpx.OK(w, nil)
}
