package alipay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

// 支付宝交易投诉（alipay.merchant.tradecomplain.*）。
//
// 本文件的接口只经过模拟网关测试，未经真实环境验证：字段名与状态枚举依据接口文档整理，
// 其中「完结投诉」所用的处理结果码（feedback_code）是不确定性最大的一处，见 CompleteComplaint。

const (
	complaintPageSize = 20  // 每页条数
	complaintMaxPages = 500 // 翻页上限，防止上游分页异常时无限循环
	complaintTextMax  = 200 // 回复 / 处理说明的最大字数
)

// complaintInfo 是投诉列表中的一条记录。
type complaintInfo struct {
	EventID      string   `json:"complain_event_id"`
	Status       string   `json:"status"`
	TradeNo      string   `json:"trade_no"`
	OutTradeNo   string   `json:"merchant_order_no"`
	CreatedAt    string   `json:"gmt_create"`
	ModifiedAt   string   `json:"gmt_modified"`
	FinishedAt   string   `json:"gmt_finished"`
	Category     string   `json:"leaf_category_name"`
	Reason       string   `json:"complain_reason"`
	Content      string   `json:"content"`
	Images       []string `json:"images"`
	Phone        string   `json:"phone_no"`
	TradeAmount  string   `json:"trade_amount"`
	ProcessCode  string   `json:"process_code"`
	ProcessMsg   string   `json:"process_message"`
	ProcessImage []string `json:"process_img_url_list"`
}

// complaintStatus 把支付宝的投诉状态归并为：0 待处理 1 处理中 2 已完成。
// 无法识别的状态按处理中对待，既不会被当作已完结而漏掉，也不会反复提醒商户处理。
func complaintStatus(s string) int {
	switch s {
	case "MERCHANT_PROCESSING":
		return 0
	case "FINISHED", "PLATFORM_FINISH", "CANCELLED", "CLOSED":
		return 2
	}
	return 1
}

func (it *complaintInfo) toComplaint() channel.Complaint {
	out := channel.Complaint{
		ThirdID:   it.EventID,
		TradeNo:   it.OutTradeNo,
		Kind:      it.Category,
		Title:     it.Reason,
		Content:   it.Content,
		Phone:     it.Phone,
		Status:    complaintStatus(it.Status),
		CreatedAt: chutil.ParseBeijing(timeLayout, it.CreatedAt),
		Detail:    map[string]any{"status": it.Status},
	}
	if amt, err := money.Parse(it.TradeAmount); err == nil {
		out.Amount = amt
	}
	for k, v := range map[string]string{
		"api_trade_no":    it.TradeNo,
		"gmt_modified":    it.ModifiedAt,
		"gmt_finished":    it.FinishedAt,
		"process_code":    it.ProcessCode,
		"process_message": it.ProcessMsg,
	} {
		if v != "" {
			out.Detail[k] = v
		}
	}
	if len(it.Images) > 0 {
		out.Detail["images"] = it.Images
	}
	if len(it.ProcessImage) > 0 {
		out.Detail["process_images"] = it.ProcessImage
	}
	return out
}

// ListComplaints 拉取 [since, until] 时间窗内的投诉（alipay.merchant.tradecomplain.batchquery），自动翻页。
// 时间窗按上游的口径过滤，这里不再按创建时间二次筛选，以免漏掉窗口内有更新的旧投诉。
func (p *Plugin) ListComplaints(ctx context.Context, ch *channel.Channel, since, until time.Time) ([]channel.Complaint, error) {
	if until.IsZero() {
		until = p.deps.Now()
	}
	if since.IsZero() || since.After(until) {
		return nil, channel.NewError("", "投诉查询的时间范围不正确")
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return nil, err
	}
	var out []channel.Complaint
	seen := map[string]bool{}
	for page := 1; page <= complaintMaxPages; page++ {
		resp, err := p.execute(ctx, c, "alipay.merchant.tradecomplain.batchquery", map[string]any{
			"begin_time": since.In(chutil.Beijing).Format(timeLayout),
			"end_time":   until.In(chutil.Beijing).Format(timeLayout),
			"page_num":   page,
			"page_size":  complaintPageSize,
		}, nil)
		if err != nil {
			return nil, definite("支付宝投诉查询失败：", err)
		}
		var items []complaintInfo
		if raw, ok := resp["trade_complain_infos"]; ok {
			if err := json.Unmarshal(raw, &items); err != nil {
				return nil, errors.New("alipay: 上游返回的投诉列表格式不正确")
			}
		}
		for i := range items {
			if items[i].EventID == "" || seen[items[i].EventID] {
				continue
			}
			seen[items[i].EventID] = true
			out = append(out, items[i].toComplaint())
		}
		if len(items) < complaintPageSize {
			break
		}
	}
	return out, nil
}

// complaintText 校验并整理提交给上游的文字内容。
func complaintText(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", channel.NewError("", "回复内容不能为空")
	}
	if len([]rune(s)) > complaintTextMax {
		return "", channel.NewError("", "回复内容不能超过 200 个字")
	}
	return s, nil
}

// ReplyComplaint 给投诉人留言（alipay.merchant.tradecomplain.reply.submit）。
// images 是已经上传到支付宝的图片 ID（alipay.merchant.image.upload 的返回值），不是图片地址。
func (p *Plugin) ReplyComplaint(ctx context.Context, ch *channel.Channel, thirdID, content string, images []string) error {
	if thirdID == "" {
		return channel.NewError("", "投诉单号不能为空")
	}
	text, err := complaintText(content)
	if err != nil {
		return err
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return err
	}
	biz := map[string]any{"complain_event_id": thirdID, "reply_content": text}
	if len(images) > 0 {
		biz["reply_images"] = strings.Join(images, ",")
	}
	if _, err := p.execute(ctx, c, "alipay.merchant.tradecomplain.reply.submit", biz, nil); err != nil {
		return definite("支付宝投诉回复失败：", err)
	}
	return nil
}

// 完结投诉时提交的处理结果。
const (
	feedbackCodeOther = "04" // 处理结果码：其他
	feedbackText      = "已与用户沟通并处理完毕"
)

// CompleteComplaint 提交处理结果（alipay.merchant.tradecomplain.feedback.submit）。
//
// 支付宝没有「商户直接完结投诉」的接口：商户提交处理结果后投诉进入「商家已反馈」，
// 由用户确认或平台判定后才真正完结。统一接口不携带处理方式，这里固定提交「其他」（04）
// 与一段通用说明；该结果码的取值与适用范围未经真实环境验证。
func (p *Plugin) CompleteComplaint(ctx context.Context, ch *channel.Channel, thirdID string) error {
	if thirdID == "" {
		return channel.NewError("", "投诉单号不能为空")
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return err
	}
	biz := map[string]any{
		"complain_event_id": thirdID,
		"feedback_code":     feedbackCodeOther,
		"feedback_content":  feedbackText,
	}
	if _, err := p.execute(ctx, c, "alipay.merchant.tradecomplain.feedback.submit", biz, nil); err != nil {
		return definite("支付宝投诉处理失败：", err)
	}
	return nil
}
