package wxpayn

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

const (
	complaintPageSize  = 50                  // 接口允许的最大分页
	complaintMaxPages  = 200                 // 单个时间窗口最多翻页数，防止异常应答造成死循环
	complaintMaxWindow = 29 * 24 * time.Hour // 接口限制查询跨度不超过 30 天
	complaintDate      = "2006-01-02"
)

// complaintItem 是投诉单列表中的一项。
type complaintItem struct {
	ComplaintID       string `json:"complaint_id"`
	ComplaintTime     string `json:"complaint_time"`
	ComplaintDetail   string `json:"complaint_detail"`
	ComplaintState    string `json:"complaint_state"`
	PayerPhone        string `json:"payer_phone"` // 用商户证书公钥加密的密文
	ProblemType       string `json:"problem_type"`
	ComplaintedMchID  string `json:"complainted_mchid"` // 被诉商户号（服务商模式下是子商户号）
	ProblemDesc       string `json:"problem_description"`
	FullRefunded      bool   `json:"complaint_full_refunded"`
	IncomingUserReply bool   `json:"incoming_user_response"`
	UserComplaintNum  int    `json:"user_complaint_times"`
	ApplyRefundAmount int64  `json:"apply_refund_amount"`
	Orders            []struct {
		TransactionID string `json:"transaction_id"`
		OutTradeNo    string `json:"out_trade_no"`
		Amount        int64  `json:"amount"`
	} `json:"complaint_order_info"`
	Media []struct {
		MediaType string   `json:"media_type"`
		MediaURL  []string `json:"media_url"`
	} `json:"complaint_media_list"`
}

var complaintKinds = map[string]string{
	"REFUND":           "申请退款",
	"SERVICE_NOT_WORK": "服务权益未生效",
	"OTHERS":           "其他",
}

func complaintStatus(state string) int {
	switch state {
	case "PROCESSING":
		return 1
	case "PROCESSED":
		return 2
	}
	return 0 // PENDING
}

// convert 转成统一的投诉结构。手机号是密文，用商户私钥解密；解密失败不影响其它字段。
func (p *Plugin) convert(c *config, it *complaintItem) channel.Complaint {
	out := channel.Complaint{
		ThirdID: it.ComplaintID,
		Kind:    chutil.FirstNonEmpty(complaintKinds[it.ProblemType], it.ProblemType),
		Title:   it.ProblemDesc,
		Content: it.ComplaintDetail,
		Status:  complaintStatus(it.ComplaintState),
		Detail: map[string]any{
			"full_refunded":          it.FullRefunded,
			"incoming_user_response": it.IncomingUserReply,
			"user_complaint_times":   it.UserComplaintNum,
		},
	}
	if t, err := time.Parse(time.RFC3339, it.ComplaintTime); err == nil {
		out.CreatedAt = t
	}
	if len(it.Orders) > 0 {
		out.TradeNo = it.Orders[0].OutTradeNo
		out.Detail["transaction_id"] = it.Orders[0].TransactionID
		if amt, err := parseFen(it.Orders[0].Amount); err == nil {
			out.Amount = amt
		}
	}
	if c.spMode && it.ComplaintedMchID != "" {
		out.Detail["complainted_mchid"] = it.ComplaintedMchID
	}
	if it.ApplyRefundAmount > 0 {
		if amt, err := parseFen(it.ApplyRefundAmount); err == nil {
			out.Detail["apply_refund_amount"] = amt
		}
	}
	var images []string
	for _, m := range it.Media {
		images = append(images, m.MediaURL...)
	}
	if len(images) > 0 {
		out.Detail["images"] = images
	}
	if it.PayerPhone != "" {
		if priv, err := c.signer(); err == nil {
			if phone, err := oaepDecrypt(priv, it.PayerPhone); err == nil {
				out.Phone = phone
			} else {
				p.deps.Logger.Warn("wxpayn: 投诉人手机号解密失败", "complaint_id", it.ComplaintID)
			}
		}
	}
	return out
}

// ListComplaints 拉取投诉单（GET /v3/merchant-service/complaints-v2）。
//
// 接口按日期（北京时间）查询且跨度不超过 30 天：这里把 [since, until] 切成若干窗口逐个翻页，
// 再按精确时间过滤。until 为零值取当前时间；since 为零值取 until 之前 29 天。
func (p *Plugin) ListComplaints(ctx context.Context, ch *channel.Channel, since, until time.Time) ([]channel.Complaint, error) {
	c, err := loadConfig(ch)
	if err != nil {
		return nil, err
	}
	if until.IsZero() {
		until = p.deps.Now()
	}
	if since.IsZero() {
		since = until.Add(-complaintMaxWindow)
	}
	if since.After(until) {
		return nil, nil
	}
	var out []channel.Complaint
	seen := map[string]bool{}
	for begin := since; !begin.After(until); begin = begin.Add(complaintMaxWindow + 24*time.Hour) {
		end := begin.Add(complaintMaxWindow)
		if end.After(until) {
			end = until
		}
		for page := 0; page < complaintMaxPages; page++ {
			var resp struct {
				Data       []complaintItem `json:"data"`
				TotalCount int             `json:"total_count"`
			}
			q := url.Values{
				"limit":      {strconv.Itoa(complaintPageSize)},
				"offset":     {strconv.Itoa(page * complaintPageSize)},
				"begin_date": {begin.In(chutil.Beijing).Format(complaintDate)},
				"end_date":   {end.In(chutil.Beijing).Format(complaintDate)},
			}
			// 服务商模式：配置了子商户号时只查该子商户；否则不限定，取全部子商户的投诉。
			if m := c.payeeMchID(); m != "" {
				q.Set("complainted_mchid", m)
			}
			err := p.call(ctx, c, request{method: http.MethodGet, path: "/v3/merchant-service/complaints-v2", query: q}, &resp)
			if err != nil {
				return nil, asChannelError("拉取微信投诉单失败：", err)
			}
			for i := range resp.Data {
				item := p.convert(c, &resp.Data[i])
				if item.ThirdID == "" || seen[item.ThirdID] {
					continue
				}
				if !item.CreatedAt.IsZero() && (item.CreatedAt.Before(since) || item.CreatedAt.After(until)) {
					continue
				}
				seen[item.ThirdID] = true
				out = append(out, item)
			}
			if len(resp.Data) < complaintPageSize || (page+1)*complaintPageSize >= resp.TotalCount {
				break
			}
		}
	}
	return out, nil
}

// complaintPath 生成单个投诉单的操作路径。
func complaintPath(thirdID, action string) string {
	return "/v3/merchant-service/complaints-v2/" + url.PathEscape(thirdID) + "/" + action
}

// ReplyComplaint 回复投诉人（POST …/complaints-v2/{id}/response）。
// images 是已通过微信「图片上传」接口得到的 media_id 列表，本方法不负责上传。
func (p *Plugin) ReplyComplaint(ctx context.Context, ch *channel.Channel, thirdID, content string, images []string) error {
	if thirdID == "" {
		return channel.NewError("", "投诉单号不能为空")
	}
	if content == "" {
		return channel.NewError("", "回复内容不能为空")
	}
	c, err := loadConfig(ch)
	if err != nil {
		return err
	}
	mchID, err := p.complaintedMchID(ctx, c, thirdID)
	if err != nil {
		return err
	}
	body := map[string]any{
		"complainted_mchid": mchID,
		"response_content":  truncateRunes(content, 200),
	}
	if len(images) > 0 {
		body["response_images"] = images
	}
	err = p.call(ctx, c, request{method: http.MethodPost, path: complaintPath(thirdID, "response"), body: body}, nil)
	return asChannelError("回复微信投诉失败：", err)
}

// CompleteComplaint 反馈投诉处理完成（POST …/complaints-v2/{id}/complete）。
func (p *Plugin) CompleteComplaint(ctx context.Context, ch *channel.Channel, thirdID string) error {
	if thirdID == "" {
		return channel.NewError("", "投诉单号不能为空")
	}
	c, err := loadConfig(ch)
	if err != nil {
		return err
	}
	mchID, err := p.complaintedMchID(ctx, c, thirdID)
	if err != nil {
		return err
	}
	body := map[string]any{"complainted_mchid": mchID}
	err = p.call(ctx, c, request{method: http.MethodPost, path: complaintPath(thirdID, "complete"), body: body}, nil)
	return asChannelError("完结微信投诉失败：", err)
}

// complaintedMchID 返回回复 / 完结投诉时的被诉商户号：普通模式为通道商户号；服务商模式为子商户号，
// 通道层面没有子商户号时（投诉按通道同步，不经过子通道）先查投诉单详情取得。
func (p *Plugin) complaintedMchID(ctx context.Context, c *config, thirdID string) (string, error) {
	if m := c.payeeMchID(); m != "" {
		return m, nil
	}
	var detail struct {
		ComplaintedMchID string `json:"complainted_mchid"`
	}
	err := p.call(ctx, c, request{method: http.MethodGet, path: "/v3/merchant-service/complaints-v2/" + url.PathEscape(thirdID)}, &detail)
	if err != nil {
		return "", notSent("查询微信投诉单的被诉商户号失败：", err) // 回复尚未发出
	}
	if detail.ComplaintedMchID == "" {
		return "", channel.NewError("", "微信投诉单缺少被诉商户号")
	}
	return detail.ComplaintedMchID, nil
}
