package complaint

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// 回复内容限制。
const (
	MaxReplyLen    = 1000
	MaxReplyImages = 9
)

// ReplyInput 是回复投诉的入参。
type ReplyInput struct {
	Content string
	Images  []string // 图片地址（http/https），最多 MaxReplyImages 张
	Actor   Actor
}

func (in *ReplyInput) validate() error {
	in.Content = strings.TrimSpace(in.Content)
	if in.Content == "" {
		return model.BadRequest("请填写回复内容")
	}
	if utf8.RuneCountInString(in.Content) > MaxReplyLen {
		return model.BadRequest("回复内容不能超过 %d 个字", MaxReplyLen)
	}
	if len(in.Images) > MaxReplyImages {
		return model.BadRequest("最多上传 %d 张图片", MaxReplyImages)
	}
	for _, img := range in.Images {
		u, err := url.Parse(img)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(img) > 1024 {
			return model.BadRequest("图片地址不正确")
		}
	}
	return in.Actor.validate()
}

func (a *Actor) validate() error {
	if a.Type != model.AuthorAdmin && a.Type != model.AuthorMerchant {
		return model.BadRequest("操作人类型不正确")
	}
	return nil
}

// Reply 回复投诉：先提交到上游，成功后记录到回复时间线，并把待处理的投诉置为处理中。
// merchantID 非 0 时只能回复自己的投诉。上游拒绝或不可用时返回业务错误，本地不落记录。
func (s *Service) Reply(ctx context.Context, merchantID, id int64, in ReplyInput) (*model.ComplaintReply, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	c, err := s.load(ctx, merchantID, id)
	if err != nil {
		return nil, err
	}
	if c.Status == model.ComplaintDone {
		return nil, model.Rejected("投诉已处理完成，不能再回复")
	}
	h, err := s.handlerOf(ctx, c.ChannelID)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), channelTimeout)
	err = h.Impl.ReplyComplaint(cctx, h.Chan, c.ThirdID, in.Content, in.Images)
	cancel()
	if err != nil {
		return nil, s.upstreamErr("回复投诉", c.ChannelID, err)
	}
	// 上游已受理：之后的落库不受请求取消影响
	ctx = context.WithoutCancel(ctx)
	r := &model.ComplaintReply{ComplaintID: c.ID, AuthorType: in.Actor.Type, Author: in.Actor.Name, Content: in.Content}
	if len(in.Images) > 0 {
		if r.Images, err = json.Marshal(in.Images); err != nil {
			return nil, err
		}
	}
	if err := store.ComplaintReplyInsert(ctx, s.d.Pool, r); err != nil {
		return nil, err
	}
	if c.Status == model.ComplaintPending {
		if _, err := store.ComplaintSetStatus(ctx, s.d.Pool, c.ID, model.ComplaintProcessing); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Complete 把投诉标记为处理完成：先通知上游，成功后更新本地状态并在时间线记一条系统记录。
// merchantID 非 0 时只能操作自己的投诉。已完成的投诉重复调用直接返回（幂等）。
func (s *Service) Complete(ctx context.Context, merchantID, id int64, actor Actor) (*model.Complaint, error) {
	if err := actor.validate(); err != nil {
		return nil, err
	}
	c, err := s.load(ctx, merchantID, id)
	if err != nil {
		return nil, err
	}
	if c.Status == model.ComplaintDone {
		return c, nil
	}
	h, err := s.handlerOf(ctx, c.ChannelID)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), channelTimeout)
	err = h.Impl.CompleteComplaint(cctx, h.Chan, c.ThirdID)
	cancel()
	if err != nil {
		return nil, s.upstreamErr("完结投诉", c.ChannelID, err)
	}
	ctx = context.WithoutCancel(ctx)
	if _, err := store.ComplaintSetStatus(ctx, s.d.Pool, c.ID, model.ComplaintDone); err != nil {
		return nil, err
	}
	who := "管理员"
	if actor.Type == model.AuthorMerchant {
		who = "商户"
	}
	note := &model.ComplaintReply{ComplaintID: c.ID, AuthorType: model.AuthorSystem, Author: actor.Name, Content: who + "已将投诉标记为处理完成"}
	if err := store.ComplaintReplyInsert(ctx, s.d.Pool, note); err != nil {
		// 状态已更新，时间线记录失败不影响结果
		s.d.Logger.WarnContext(ctx, "complaint: 写入完结记录失败", "complaint_id", c.ID, "err", err)
	}
	return store.ComplaintGet(ctx, s.d.Pool, c.ID)
}
