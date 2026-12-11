package merchant

import (
	"net/http"
	"strconv"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/complaint"
)

// 本文件是到投诉服务（internal/service/complaint）的适配层：回复与完结需要同步给上游通道，必须由投诉服务完成。
// 调用前 handler 已用 account.ComplaintOf 做过归属校验；投诉服务内部还会按 merchantID 再校验一次。

func pathParamID(id int64) string { return strconv.FormatInt(id, 10) }

// merchantActor 是商户在投诉时间线里的署名：只用商户号，不暴露邮箱等信息。
func merchantActor(m *model.Merchant) complaint.Actor {
	return complaint.Actor{Type: model.AuthorMerchant, Name: strconv.FormatInt(m.ID, 10)}
}

// replyComplaint 以商户身份回复投诉。
func (h *handler) replyComplaint(r *http.Request, m *model.Merchant, c *model.Complaint, content string, images []string) error {
	_, err := h.a.Complaint.Reply(r.Context(), m.ID, c.ID, complaint.ReplyInput{Content: content, Images: images, Actor: merchantActor(m)})
	return err
}

// finishComplaint 以商户身份把投诉标记为处理完成。
func (h *handler) finishComplaint(r *http.Request, m *model.Merchant, c *model.Complaint) error {
	_, err := h.a.Complaint.Complete(r.Context(), m.ID, c.ID, merchantActor(m))
	return err
}

// canHandleComplaint 报告该投诉当前能否在线回复 / 完结（通道存在、已启用且支持投诉处理，且投诉尚未完成）。
func (h *handler) canHandleComplaint(r *http.Request, c *model.Complaint) bool {
	if c.Status == model.ComplaintDone {
		return false
	}
	d, err := h.a.Complaint.Get(r.Context(), c.MerchantID, c.ID)
	return err == nil && d.CanHandle
}
