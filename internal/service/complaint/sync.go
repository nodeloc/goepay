package complaint

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// 同步参数。
const (
	SyncWindow     = 30 * 24 * time.Hour // 每次同步回看的时间窗口（投诉在创建后较长时间内仍会变更状态）
	channelTimeout = 60 * time.Second    // 单个通道一次上游调用的超时
	syncLockTTL    = 10 * time.Minute
	syncSkew       = 5 * time.Minute
)

// SyncError 是某个通道同步失败的说明（可展示，不含密钥）。
type SyncError struct {
	ChannelID   int64  `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	Msg         string `json:"msg"`
}

// SyncResult 是一次同步的结果。
type SyncResult struct {
	Channels int         `json:"channels"` // 参与同步的通道数
	Created  int         `json:"created"`  // 新增的投诉
	Updated  int         `json:"updated"`  // 已存在、本次刷新的投诉
	Failed   int         `json:"failed"`   // 同步失败的通道数
	Errors   []SyncError `json:"errors"`
}

// ErrSyncRunning 表示已有一次同步在进行中。
var ErrSyncRunning = model.Conflict("投诉正在同步中，请稍后再试")

// Sync 遍历全部已启用、插件支持投诉的通道，拉取最近 SyncWindow 内的投诉并落库（complaint_sync 任务与后台「手动同步」共用）。
// 单个通道失败不影响其它通道，失败信息记在结果里；同一时刻只允许一次同步，重入时返回 ErrSyncRunning。
func (s *Service) Sync(ctx context.Context) (*SyncResult, error) {
	return s.sync(ctx, 0)
}

// SyncChannel 只同步指定通道。通道不存在、已停用或不支持投诉时返回业务错误。
func (s *Service) SyncChannel(ctx context.Context, channelID int64) (*SyncResult, error) {
	if channelID <= 0 {
		return nil, model.BadRequest("请选择要同步的通道")
	}
	return s.sync(ctx, channelID)
}

func (s *Service) sync(ctx context.Context, only int64) (*SyncResult, error) {
	if s.d.Cache != nil {
		lock, err := s.d.Cache.TryLock(ctx, "complaint:sync", syncLockTTL)
		if errors.Is(err, cache.ErrLockNotAcquired) {
			return nil, ErrSyncRunning
		}
		if err != nil {
			// Redis 不可用时不加锁继续：落库是幂等的 upsert，并发同步只是多调几次上游
			s.d.Logger.WarnContext(ctx, "complaint: 获取同步锁失败，本次不加锁继续", "err", err)
		} else {
			defer func() { _ = lock.Unlock(context.WithoutCancel(ctx)) }()
		}
	}

	var targets []model.Channel
	if only != 0 {
		h, err := s.handlerOf(ctx, only)
		if err != nil {
			return nil, err
		}
		targets = []model.Channel{*h.Model}
	} else {
		all, err := store.ChannelsAll(ctx, s.d.Pool)
		if err != nil {
			return nil, err
		}
		for _, mc := range all {
			if mc.Status != model.StatusOn {
				continue
			}
			if _, ok := complainerOf(mc.Plugin); ok {
				targets = append(targets, mc)
			}
		}
	}

	res := &SyncResult{Errors: []SyncError{}}
	// 截止时间向后留出余量，容忍与上游之间的时钟偏差（否则刚产生的投诉可能被窗口挡在外面）
	now := s.d.Now()
	since, until := now.Add(-SyncWindow), now.Add(syncSkew)
	for i := range targets {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		mc := &targets[i]
		res.Channels++
		created, updated, err := s.syncOne(ctx, mc, since, until)
		res.Created += created
		res.Updated += updated
		if err != nil {
			if errors.Is(err, channel.ErrNotSupported) {
				continue // 该通道未开通投诉能力，不算失败
			}
			res.Failed++
			res.Errors = append(res.Errors, SyncError{ChannelID: mc.ID, ChannelName: mc.Name, Msg: model.ErrMsg(s.upstreamErr("同步投诉", mc.ID, err), "同步失败")})
		}
	}
	return res, nil
}

// syncOne 同步一个通道。
func (s *Service) syncOne(ctx context.Context, mc *model.Channel, since, until time.Time) (created, updated int, err error) {
	impl, ok := complainerOf(mc.Plugin)
	if !ok {
		return 0, 0, channel.ErrNotSupported
	}
	ch, err := s.buildChannel(ctx, mc)
	if err != nil {
		return 0, 0, err
	}
	cctx, cancel := context.WithTimeout(ctx, channelTimeout)
	items, err := impl.ListComplaints(cctx, ch, since, until)
	cancel()
	if err != nil {
		return 0, 0, err
	}
	for i := range items {
		isNew, err := s.save(ctx, mc.ID, &items[i])
		if err != nil {
			return created, updated, err
		}
		if isNew {
			created++
		} else {
			updated++
		}
	}
	return created, updated, nil
}

// save 落库一条上游投诉：按上游给出的订单号关联平台订单与商户。
func (s *Service) save(ctx context.Context, channelID int64, in *channel.Complaint) (bool, error) {
	if in.ThirdID == "" {
		return false, nil
	}
	status := int16(in.Status)
	if status < model.ComplaintPending || status > model.ComplaintDone {
		status = model.ComplaintProcessing
	}
	c := &model.Complaint{
		ChannelID: channelID, ThirdID: in.ThirdID, Kind: clip(in.Kind, 64), Title: clip(in.Title, 200), Content: clip(in.Content, 4000),
		Phone: clip(in.Phone, 32), Amount: in.Amount, Status: status, CreatedAt: in.CreatedAt,
	}
	detail := in.Detail
	if in.TradeNo != "" {
		o, err := s.findOrder(ctx, channelID, in.TradeNo)
		if err != nil {
			return false, err
		}
		if o != nil {
			c.TradeNo, c.MerchantID = o.TradeNo, o.MerchantID
		} else {
			// 关联不到平台订单：保留上游给出的单号，便于人工核对
			if detail == nil {
				detail = map[string]any{}
			}
			detail["upstream_trade_no"] = in.TradeNo
		}
	}
	if len(detail) > 0 {
		raw, err := json.Marshal(detail)
		if err != nil {
			return false, err
		}
		c.Detail = raw
	}
	return store.ComplaintUpsert(ctx, s.d.Pool, c)
}

// findOrder 按上游给出的订单号找平台订单：先按订单在上游的商户订单号（设置了「上游订单号前缀」时带前缀，
// 未设置时就是平台订单号），再按上游交易号；必须是同一通道的订单。找不到返回 (nil, nil)。
func (s *Service) findOrder(ctx context.Context, channelID int64, no string) (*model.Order, error) {
	o, err := store.OrderGetByUpstreamNo(ctx, s.d.Pool, no)
	if errors.Is(err, store.ErrNotFound) {
		o, err = store.OrderGetByAPITradeNo(ctx, s.d.Pool, no)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if o.ChannelID != channelID {
		return nil, nil
	}
	return o, nil
}

// clip 按字符数截断。
func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
