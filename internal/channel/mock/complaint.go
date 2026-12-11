package mock

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/money"
)

// complaintKey 定位一条投诉的处理记录：不同通道互不影响。
type complaintKey struct {
	channelID int64
	thirdID   string
}

// complaintState 是进程内保存的处理记录。
type complaintState struct {
	status  int
	replies []Reply
}

// Reply 是一次投诉回复。
type Reply struct {
	Content string    `json:"content"`
	Images  []string  `json:"images,omitempty"`
	At      time.Time `json:"at"`
}

// complaintJSON 是通道参数 complaints 中一条投诉的格式。
type complaintJSON struct {
	ThirdID   string       `json:"third_id"`
	TradeNo   string       `json:"trade_no"`
	Kind      string       `json:"kind"`
	Title     string       `json:"title"`
	Content   string       `json:"content"`
	Phone     string       `json:"phone"`
	Amount    money.Amount `json:"amount"`
	Status    int          `json:"status"`
	CreatedAt time.Time    `json:"created_at"`
}

// samples 返回内置的投诉样例，时间相对当前时间生成，保证总能落在同步窗口内。
func (p *Plugin) samples() []channel.Complaint {
	now := p.deps.Now()
	return []channel.Complaint{
		{ThirdID: "MOCKC0001", Kind: "交易纠纷", Title: "付款后未收到商品", Content: "已付款两天，商家一直没有发货，申请退款。",
			Phone: "13800000001", Amount: 9900, Status: 0, CreatedAt: now.Add(-2 * time.Hour)},
		{ThirdID: "MOCKC0002", Kind: "服务质量", Title: "商品与描述不符", Content: "收到的商品与页面描述差距很大。",
			Phone: "13800000002", Amount: 25800, Status: 1, CreatedAt: now.Add(-26 * time.Hour)},
		{ThirdID: "MOCKC0003", Kind: "其他", Title: "重复扣款", Content: "同一笔订单被扣了两次款。",
			Phone: "13800000003", Amount: 1200, Status: 2, CreatedAt: now.Add(-72 * time.Hour)},
	}
}

// load 读取投诉基础数据：通道参数 complaints 有内容时解析之，否则用内置样例。
func (p *Plugin) load(ch *channel.Channel) ([]channel.Complaint, error) {
	raw := cfg(ch, "complaints", "")
	if raw == "" {
		return p.samples(), nil
	}
	var items []complaintJSON
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, channel.NewError("", "测试通道的投诉数据不是合法的 JSON 数组")
	}
	now := p.deps.Now()
	out := make([]channel.Complaint, 0, len(items))
	for _, it := range items {
		if it.ThirdID == "" {
			return nil, channel.NewError("", "测试通道的投诉数据缺少 third_id")
		}
		if it.CreatedAt.IsZero() {
			it.CreatedAt = now
		}
		out = append(out, channel.Complaint{
			ThirdID: it.ThirdID, TradeNo: it.TradeNo, Kind: it.Kind, Title: it.Title, Content: it.Content,
			Phone: it.Phone, Amount: it.Amount, Status: it.Status, CreatedAt: it.CreatedAt,
		})
	}
	return out, nil
}

func channelID(ch *channel.Channel) int64 {
	if ch == nil {
		return 0
	}
	return ch.ID
}

// ListComplaints 返回创建时间落在 [since, until] 内的投诉（零值表示不限），并叠加进程内记录的处理状态与回复。
func (p *Plugin) ListComplaints(ctx context.Context, ch *channel.Channel, since, until time.Time) ([]channel.Complaint, error) {
	items, err := p.load(ch)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]channel.Complaint, 0, len(items))
	for _, c := range items {
		if (!since.IsZero() && c.CreatedAt.Before(since)) || (!until.IsZero() && c.CreatedAt.After(until)) {
			continue
		}
		if st, ok := p.complaints[complaintKey{channelID(ch), c.ThirdID}]; ok {
			c.Status = st.status
			if len(st.replies) > 0 {
				c.Detail = map[string]any{"replies": append([]Reply(nil), st.replies...)}
			}
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// find 确认投诉存在并返回其基础状态。
func (p *Plugin) find(ch *channel.Channel, thirdID string) (int, error) {
	items, err := p.load(ch)
	if err != nil {
		return 0, err
	}
	for _, c := range items {
		if c.ThirdID == thirdID {
			return c.Status, nil
		}
	}
	return 0, channel.NewError("", "投诉单不存在")
}

// state 取（必要时创建）一条投诉的处理记录。调用方需持有 p.mu。
func (p *Plugin) state(ch *channel.Channel, thirdID string, base int) *complaintState {
	key := complaintKey{channelID(ch), thirdID}
	st, ok := p.complaints[key]
	if !ok {
		st = &complaintState{status: base}
		p.complaints[key] = st
	}
	return st
}

// ReplyComplaint 记录一条回复，并把待处理的投诉置为处理中。
func (p *Plugin) ReplyComplaint(ctx context.Context, ch *channel.Channel, thirdID, content string, images []string) error {
	if content == "" {
		return channel.NewError("", "回复内容不能为空")
	}
	base, err := p.find(ch, thirdID)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.state(ch, thirdID, base)
	if st.status == 2 {
		return channel.NewError("", "投诉已完结，不能再回复")
	}
	st.replies = append(st.replies, Reply{Content: content, Images: append([]string(nil), images...), At: p.deps.Now()})
	if st.status == 0 {
		st.status = 1
	}
	return nil
}

// CompleteComplaint 把投诉置为已完成（重复调用无副作用）。
func (p *Plugin) CompleteComplaint(ctx context.Context, ch *channel.Channel, thirdID string) error {
	base, err := p.find(ch, thirdID)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state(ch, thirdID, base).status = 2
	return nil
}

// Replies 返回进程内记录的某条投诉的回复，供测试断言。
func (p *Plugin) Replies(ch *channel.Channel, thirdID string) []Reply {
	p.mu.Lock()
	defer p.mu.Unlock()
	if st, ok := p.complaints[complaintKey{channelID(ch), thirdID}]; ok {
		return append([]Reply(nil), st.replies...)
	}
	return nil
}
