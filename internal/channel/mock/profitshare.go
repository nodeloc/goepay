package mock

import (
	"context"
	"sort"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/money"
)

// 模拟分账。结果由接收方账号（PSReceiver.Account）的前缀决定，与代付的约定一致：
//
//	fail…            添加接收方失败；分账时该接收方失败
//	pending…         分账时处理中，ProfitShareQuery 时成功
//	pendingfail…     分账时处理中，查询时失败
//	pendingforever…  一直处理中
//	returnfail…      分账成功，但回退失败
//	returnpending…   分账成功；回退第一次处理中，用相同回退单号再次调用时成功
//	其它             成功
//
// 与投诉一样，分账记录保存在进程内存中（mock 没有上游可以查询），不含任何密钥，
// 进程重启后清空；测试可以用 Share / ShareReceivers / ShareReturns 断言插件收到的请求。

// shareKey 定位一条分账相关记录：不同通道互不影响。
type shareKey struct {
	channelID int64
	no        string // 分账单号 / 回退单号 / 接收方账号 / 订单号，视所在的表而定
}

// ShareRecord 是进程内保存的一笔分账。
type ShareRecord struct {
	ShareNo   string
	TradeNo   string // 平台订单号
	Receivers []channel.PSShare
	Finish    bool
}

// ReturnRecord 是进程内保存的一笔分账回退。
type ReturnRecord struct {
	ReturnNo string
	ShareNo  string
	Account  string
	Amount   money.Amount
	Calls    int // 以同一回退单号调用的次数
}

// shareState 是分账相关的全部进程内记录，由 Plugin.mu 保护。
type shareState struct {
	receivers map[shareKey]channel.PSReceiver
	shares    map[shareKey]*ShareRecord
	returns   map[shareKey]*ReturnRecord
	finished  map[shareKey]string // 订单号 → 完结它的分账单号
}

func newShareState() shareState {
	return shareState{
		receivers: map[shareKey]channel.PSReceiver{},
		shares:    map[shareKey]*ShareRecord{},
		returns:   map[shareKey]*ReturnRecord{},
		finished:  map[shareKey]string{},
	}
}

// AddReceiver 登记分账接收方；账号以 fail 开头时模拟上游拒绝。重复登记视为成功。
func (p *Plugin) AddReceiver(ctx context.Context, ch *channel.Channel, r channel.PSReceiver) error {
	if r.Account == "" || r.Type == "" {
		return channel.NewError("", "分账接收方不完整")
	}
	if strings.HasPrefix(r.Account, "fail") {
		return channel.NewError("MOCK_RECEIVER_INVALID", "测试通道：模拟添加分账接收方失败")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.share.receivers[shareKey{channelID(ch), r.Account}] = r
	return nil
}

// DeleteReceiver 解除分账接收方（不存在也视为成功）。
func (p *Plugin) DeleteReceiver(ctx context.Context, ch *channel.Channel, r channel.PSReceiver) error {
	if r.Account == "" {
		return channel.NewError("", "分账接收方不完整")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.share.receivers, shareKey{channelID(ch), r.Account})
	return nil
}

// shareStatus 按账号前缀给出单个接收方的分账结果；query 为 true 时是查询阶段的结果。
func shareStatus(account string, query bool) channel.RefundStatus {
	switch {
	case strings.HasPrefix(account, "fail"):
		return channel.StatusFailed
	case strings.HasPrefix(account, "pendingforever"):
		return channel.StatusProcessing
	case strings.HasPrefix(account, "pendingfail"):
		if query {
			return channel.StatusFailed
		}
		return channel.StatusProcessing
	case strings.HasPrefix(account, "pending"):
		if query {
			return channel.StatusSuccess
		}
		return channel.StatusProcessing
	}
	return channel.StatusSuccess
}

// shareResult 汇总各接收方的结果：仍有处理中为处理中，全部失败为失败，其余为成功。
func shareResult(shareNo string, receivers []channel.PSShare, query bool) *channel.ProfitShareResult {
	res := &channel.ProfitShareResult{APIShareNo: "MOCKP" + shareNo}
	var pending, failed int
	for _, r := range receivers {
		item := channel.PSShareResult{Account: r.Receiver.Account, Amount: r.Amount, Status: shareStatus(r.Receiver.Account, query)}
		switch item.Status {
		case channel.StatusProcessing:
			pending++
		case channel.StatusFailed:
			failed++
			item.Msg = "测试通道：模拟分账失败"
			res.Msg = item.Msg
		}
		res.Receivers = append(res.Receivers, item)
	}
	switch {
	case pending > 0:
		res.Status = channel.StatusProcessing
	case failed == len(receivers):
		res.Status = channel.StatusFailed
	default:
		res.Status = channel.StatusSuccess
	}
	return res
}

// ProfitShare 模拟请求分账，以 ShareNo 幂等：同一分账单号重复请求返回首次请求的结果，不会重复记账。
// 订单已经完结分账（Finish 或 ProfitShareFinish）后，新的分账单一律失败。
func (p *Plugin) ProfitShare(ctx context.Context, req *channel.ProfitShareRequest) (*channel.ProfitShareResult, error) {
	if req == nil || req.Order == nil || req.ShareNo == "" {
		return nil, channel.NewError("", "分账请求不完整")
	}
	if len(req.Receivers) == 0 {
		return nil, channel.NewError("", "分账接收方不能为空")
	}
	var total money.Amount
	for _, r := range req.Receivers {
		if r.Receiver.Account == "" || r.Amount <= 0 {
			return nil, channel.NewError("", "分账接收方或金额不正确")
		}
		total += r.Amount
	}
	if total > req.Order.Amount {
		return nil, channel.NewError("", "分账金额超过订单金额")
	}
	id := channelID(req.Channel)
	p.mu.Lock()
	defer p.mu.Unlock()
	if rec, ok := p.share.shares[shareKey{id, req.ShareNo}]; ok {
		return shareResult(rec.ShareNo, rec.Receivers, false), nil
	}
	orderKey := shareKey{id, req.Order.TradeNo}
	if by, ok := p.share.finished[orderKey]; ok && by != req.ShareNo {
		return &channel.ProfitShareResult{Status: channel.StatusFailed, Msg: "测试通道：订单已完结分账"}, nil
	}
	p.share.shares[shareKey{id, req.ShareNo}] = &ShareRecord{
		ShareNo:   req.ShareNo,
		TradeNo:   req.Order.TradeNo,
		Receivers: append([]channel.PSShare(nil), req.Receivers...),
		Finish:    req.Finish,
	}
	if req.Finish {
		p.share.finished[orderKey] = req.ShareNo
	}
	return shareResult(req.ShareNo, req.Receivers, false), nil
}

// ProfitShareQuery 模拟分账查询。进程内没有该分账单的记录时（例如进程重启过），
// 退而用请求里的 Receivers 计算；两者都没有则返回处理中并说明原因。
func (p *Plugin) ProfitShareQuery(ctx context.Context, req *channel.ProfitShareRequest) (*channel.ProfitShareResult, error) {
	if req == nil || req.ShareNo == "" {
		return nil, channel.NewError("", "分账查询请求不完整")
	}
	p.mu.Lock()
	rec, ok := p.share.shares[shareKey{channelID(req.Channel), req.ShareNo}]
	receivers := req.Receivers
	if ok {
		receivers = append([]channel.PSShare(nil), rec.Receivers...)
	}
	p.mu.Unlock()
	if len(receivers) == 0 {
		return &channel.ProfitShareResult{Status: channel.StatusProcessing, Msg: "测试通道：查无此分账单"}, nil
	}
	return shareResult(req.ShareNo, receivers, true), nil
}

// ProfitShareReturn 模拟分账回退，以 ReturnNo 幂等。
func (p *Plugin) ProfitShareReturn(ctx context.Context, req *channel.ProfitShareReturnRequest) (*channel.ProfitShareResult, error) {
	if req == nil || req.ReturnNo == "" || req.Receiver.Account == "" {
		return nil, channel.NewError("", "分账回退请求不完整")
	}
	if req.Amount <= 0 {
		return nil, channel.NewError("", "回退金额必须大于 0")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	key := shareKey{channelID(req.Channel), req.ReturnNo}
	rec, ok := p.share.returns[key]
	if !ok {
		rec = &ReturnRecord{ReturnNo: req.ReturnNo, ShareNo: req.ShareNo, Account: req.Receiver.Account, Amount: req.Amount}
		p.share.returns[key] = rec
	}
	rec.Calls++
	item := channel.PSShareResult{Account: rec.Account, Amount: rec.Amount, Status: channel.StatusSuccess}
	switch {
	case strings.HasPrefix(rec.Account, "returnfail"):
		item.Status = channel.StatusFailed
		item.Msg = "测试通道：模拟分账回退失败"
	case strings.HasPrefix(rec.Account, "returnpending") && rec.Calls == 1:
		item.Status = channel.StatusProcessing
	}
	return &channel.ProfitShareResult{
		Status:     item.Status,
		APIShareNo: "MOCKPR" + rec.ReturnNo,
		Msg:        item.Msg,
		Receivers:  []channel.PSShareResult{item},
	}, nil
}

// ProfitShareFinish 完结分账：之后该订单的新分账单一律失败。同一完结单号重复调用无副作用；
// 订单已被别的单号完结时返回业务错误。
func (p *Plugin) ProfitShareFinish(ctx context.Context, ch *channel.Channel, o *channel.Order, shareNo string) error {
	if o == nil || shareNo == "" {
		return channel.NewError("", "完结分账请求不完整")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	key := shareKey{channelID(ch), o.TradeNo}
	if by, ok := p.share.finished[key]; ok && by != shareNo {
		return channel.NewError("MOCK_ALREADY_FINISHED", "测试通道：订单已完结分账")
	}
	p.share.finished[key] = shareNo
	return nil
}

// Share 返回进程内记录的一笔分账，供测试断言。
func (p *Plugin) Share(ch *channel.Channel, shareNo string) (ShareRecord, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	rec, ok := p.share.shares[shareKey{channelID(ch), shareNo}]
	if !ok {
		return ShareRecord{}, false
	}
	out := *rec
	out.Receivers = append([]channel.PSShare(nil), rec.Receivers...)
	return out, true
}

// ShareFinished 报告订单是否已完结分账，供测试断言。
func (p *Plugin) ShareFinished(ch *channel.Channel, tradeNo string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.share.finished[shareKey{channelID(ch), tradeNo}]
	return ok
}

// ShareReceivers 返回通道上已登记的分账接收方（按账号排序），供测试断言。
func (p *Plugin) ShareReceivers(ch *channel.Channel) []channel.PSReceiver {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []channel.PSReceiver
	for k, r := range p.share.receivers {
		if k.channelID == channelID(ch) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Account < out[j].Account })
	return out
}

// ShareReturns 返回通道上记录的分账回退（按回退单号排序），供测试断言。
func (p *Plugin) ShareReturns(ch *channel.Channel) []ReturnRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []ReturnRecord
	for k, r := range p.share.returns {
		if k.channelID == channelID(ch) {
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ReturnNo < out[j].ReturnNo })
	return out
}
