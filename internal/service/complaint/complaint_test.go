package complaint_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/complaint"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// plainPlugin 是不支持投诉的最小插件，用来确认同步会跳过这类通道。
type plainPlugin struct{}

func (plainPlugin) Info() channel.Info {
	return channel.Info{Name: "plain_test", Title: "无投诉能力的测试插件", PayTypes: []string{"alipay"}}
}
func (plainPlugin) Submit(context.Context, *channel.PayRequest) (*channel.PayResult, error) {
	return nil, channel.ErrNotSupported
}
func (plainPlugin) Notify(context.Context, *channel.NotifyRequest) (*channel.NotifyResult, error) {
	return nil, channel.ErrNotSupported
}

var (
	pluginOnce sync.Once
	mockPlugin *mock.Plugin
)

// 通道注册表是进程级的：本包的全部测试共用一次注册。
func registerPlugins() {
	pluginOnce.Do(func() {
		if p, ok := channel.Get("mock"); ok {
			mockPlugin = p.(*mock.Plugin)
		} else {
			mockPlugin = mock.New(channel.Deps{})
			channel.Register(mockPlugin)
		}
		channel.Register(plainPlugin{})
	})
}

type env struct {
	t     *testing.T
	ctx   context.Context
	pool  *pgxpool.Pool
	cache *cache.Cache
	svc   *complaint.Service
}

func setup(t *testing.T) *env {
	t.Helper()
	registerPlugins()
	pool := testutil.NewDB(t)
	c, _ := testutil.NewMiniRedis(t)
	return &env{
		t: t, ctx: testutil.Ctx(t), pool: pool, cache: c,
		svc: complaint.New(complaint.Deps{Pool: pool, Cache: c, Secret: testutil.NewSecret(t)}),
	}
}

// tid 生成本测试专用的上游投诉单号：mock 插件的处理状态是进程级的（按通道 ID + 单号），必须避免不同测试互相影响。
func tid(tag string) string {
	return fmt.Sprintf("TC%s%d%d", tag, time.Now().UnixNano()%1_000_000_000, testutil.Seq())
}

type item map[string]any

// channelWith 创建一个 mock 通道，其投诉数据由通道参数 complaints 给出。
func (e *env) channelWith(items ...item) *model.Channel {
	e.t.Helper()
	raw, _ := json.Marshal(items)
	cfg, _ := json.Marshal(map[string]string{"complaints": string(raw)})
	return testutil.NewChannel(e.t, e.pool, func(c *model.Channel) { c.Config = string(cfg) })
}

func (e *env) byThird(channelID int64, third string) *model.Complaint {
	e.t.Helper()
	c, err := store.ComplaintGetByThirdID(e.ctx, e.pool, channelID, third)
	if err != nil {
		e.t.Fatalf("投诉 %s 未落库：%v", third, err)
	}
	return c
}

func wantStatus(t *testing.T, err error, status int) *model.BizError {
	t.Helper()
	be, ok := model.AsBizError(err)
	if !ok || be.HTTPStatus != status {
		t.Fatalf("期望 %d 业务错误，得到：%v", status, err)
	}
	return be
}

var (
	admin = complaint.Actor{Type: model.AuthorAdmin, Name: "root"}
)

func TestSync(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.pool)
	a, b, c := tid("A"), tid("B"), tid("C")

	// 先建通道拿到 ID，再建订单，最后把投诉数据写进通道参数
	ch := e.channelWith()
	byNo := testutil.NewPaidOrder(t, e.pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	byAPI := testutil.NewPaidOrder(t, e.pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	other := testutil.NewPaidOrder(t, e.pool, m.ID) // 不属于该通道的订单
	raw, _ := json.Marshal([]item{
		{"third_id": a, "trade_no": byNo.TradeNo, "kind": "交易纠纷", "title": "未收到商品", "content": "申请退款", "phone": "13800000001", "amount": "99.00", "status": 0},
		{"third_id": b, "trade_no": byAPI.APITradeNo, "title": "按上游单号关联", "status": 1},
		{"third_id": c, "trade_no": other.TradeNo, "title": "关联不到", "status": 0},
	})
	cfg, _ := json.Marshal(map[string]string{"complaints": string(raw)})
	if _, err := store.ChannelUpdate(e.ctx, e.pool, ch.ID, store.Fields{"config": string(cfg)}); err != nil {
		t.Fatal(err)
	}
	// 以下通道都不应参与同步：已停用、插件不支持投诉
	off := e.channelWith(item{"third_id": tid("OFF"), "title": "停用通道的投诉"})
	if _, err := store.ChannelUpdate(e.ctx, e.pool, off.ID, store.Fields{"status": model.StatusOff}); err != nil {
		t.Fatal(err)
	}
	testutil.NewChannel(t, e.pool, func(c *model.Channel) { c.Plugin = "plain_test" })

	res, err := e.svc.Sync(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Channels != 1 || res.Created != 3 || res.Updated != 0 || res.Failed != 0 {
		t.Fatalf("首次同步结果不对：%+v", res)
	}
	ca := e.byThird(ch.ID, a)
	if ca.MerchantID != m.ID || ca.TradeNo != byNo.TradeNo || ca.Amount != 9900 || ca.Status != model.ComplaintPending || ca.Title != "未收到商品" {
		t.Fatalf("投诉 A 落库不对：%+v", ca)
	}
	cb := e.byThird(ch.ID, b)
	if cb.MerchantID != m.ID || cb.TradeNo != byAPI.TradeNo || cb.Status != model.ComplaintProcessing {
		t.Fatalf("投诉 B 应按上游交易号关联到订单：%+v", cb)
	}
	cc := e.byThird(ch.ID, c)
	if cc.MerchantID != 0 || cc.TradeNo != "" || !strings.Contains(string(cc.Detail), other.TradeNo) {
		t.Fatalf("投诉 C 不应关联其它通道的订单，但应保留上游单号：%+v detail=%s", cc, cc.Detail)
	}

	// 再次同步：只刷新，不重复创建
	res, err = e.svc.Sync(e.ctx)
	if err != nil || res.Created != 0 || res.Updated != 3 {
		t.Fatalf("再次同步结果不对：%+v %v", res, err)
	}
	if n, _ := e.svc.PendingCount(e.ctx, 0); n != 2 {
		t.Fatalf("全站待处理应为 2：%d", n)
	}
	if n, _ := e.svc.PendingCount(e.ctx, m.ID); n != 1 {
		t.Fatalf("商户待处理应为 1：%d", n)
	}

	// 单通道同步
	if res, err = e.svc.SyncChannel(e.ctx, ch.ID); err != nil || res.Channels != 1 || res.Updated != 3 {
		t.Fatalf("单通道同步不对：%+v %v", res, err)
	}
	_, err = e.svc.SyncChannel(e.ctx, off.ID)
	wantStatus(t, err, 422)
	_, err = e.svc.SyncChannel(e.ctx, 987654)
	wantStatus(t, err, 422)

	// 列表：商户视角强制按归属过滤
	items, total, err := e.svc.List(e.ctx, 0, store.ComplaintFilter{}, store.Page{})
	if err != nil || total != 3 || len(items) != 3 {
		t.Fatalf("管理员列表不对：%d %v", total, err)
	}
	m2 := testutil.NewMerchant(t, e.pool)
	items, total, err = e.svc.List(e.ctx, m.ID, store.ComplaintFilter{MerchantID: m2.ID}, store.Page{})
	if err != nil || total != 2 {
		t.Fatalf("商户列表应只含自己的 2 条：%d %v", total, err)
	}
	for _, it := range items {
		if it.MerchantID != m.ID {
			t.Fatalf("商户列表混入了其它商户的投诉：%+v", it)
		}
	}
	if _, total, _ = e.svc.List(e.ctx, m2.ID, store.ComplaintFilter{}, store.Page{}); total != 0 {
		t.Fatalf("其它商户不应看到任何投诉：%d", total)
	}
}

func TestSyncBadChannelDoesNotBlockOthers(t *testing.T) {
	e := setup(t)
	good := tid("G")
	bad := testutil.NewChannel(t, e.pool, func(c *model.Channel) { c.Config = `{"complaints":"not-json"}` })
	ok := e.channelWith(item{"third_id": good, "title": "正常通道的投诉"})

	res, err := e.svc.Sync(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Channels != 2 || res.Failed != 1 || res.Created != 1 || len(res.Errors) != 1 || res.Errors[0].ChannelID != bad.ID {
		t.Fatalf("一个通道失败不应影响其它通道：%+v", res)
	}
	e.byThird(ok.ID, good)
}

func TestSyncLocked(t *testing.T) {
	e := setup(t)
	lock, err := e.cache.TryLock(e.ctx, "complaint:sync", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Sync(e.ctx); !errors.Is(err, complaint.ErrSyncRunning) {
		t.Fatalf("同步进行中应返回 ErrSyncRunning：%v", err)
	}
	_ = lock.Unlock(e.ctx)
	if _, err := e.svc.Sync(e.ctx); err != nil {
		t.Fatalf("释放后应可同步：%v", err)
	}
}

func TestReplyAndComplete(t *testing.T) {
	e := setup(t)
	owner := testutil.NewMerchant(t, e.pool)
	stranger := testutil.NewMerchant(t, e.pool)
	third := tid("R")
	ch := e.channelWith()
	o := testutil.NewPaidOrder(t, e.pool, owner.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	raw, _ := json.Marshal([]item{{"third_id": third, "trade_no": o.TradeNo, "title": "商品有问题", "status": 0}})
	cfg, _ := json.Marshal(map[string]string{"complaints": string(raw)})
	if _, err := store.ChannelUpdate(e.ctx, e.pool, ch.ID, store.Fields{"config": string(cfg)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Sync(e.ctx); err != nil {
		t.Fatal(err)
	}
	c := e.byThird(ch.ID, third)
	merchantActor := complaint.Actor{Type: model.AuthorMerchant, Name: fmt.Sprint(owner.ID)}

	// 入参校验
	_, err := e.svc.Reply(e.ctx, 0, c.ID, complaint.ReplyInput{Content: "  ", Actor: admin})
	wantStatus(t, err, 400)
	_, err = e.svc.Reply(e.ctx, 0, c.ID, complaint.ReplyInput{Content: "见图", Images: []string{"javascript:alert(1)"}, Actor: admin})
	wantStatus(t, err, 400)
	_, err = e.svc.Reply(e.ctx, 0, c.ID, complaint.ReplyInput{Content: "缺操作人"})
	wantStatus(t, err, 400)

	// 归属：其它商户看不到、不能回复、不能完结
	_, err = e.svc.Get(e.ctx, stranger.ID, c.ID)
	wantStatus(t, err, 404)
	_, err = e.svc.Reply(e.ctx, stranger.ID, c.ID, complaint.ReplyInput{Content: "越权回复", Actor: complaint.Actor{Type: model.AuthorMerchant, Name: "x"}})
	wantStatus(t, err, 404)
	_, err = e.svc.Complete(e.ctx, stranger.ID, c.ID, complaint.Actor{Type: model.AuthorMerchant, Name: "x"})
	wantStatus(t, err, 404)
	_, err = e.svc.Get(e.ctx, 0, 999999)
	wantStatus(t, err, 404)

	// 商户回复：落时间线，待处理 → 处理中
	r, err := e.svc.Reply(e.ctx, owner.ID, c.ID, complaint.ReplyInput{
		Content: "已为您补发，请留意物流", Images: []string{"https://img.example.com/proof.png"}, Actor: merchantActor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.ID == 0 || r.AuthorType != model.AuthorMerchant || !strings.Contains(string(r.Images), "proof.png") {
		t.Fatalf("回复记录不对：%+v", r)
	}
	// 管理员回复
	if _, err := e.svc.Reply(e.ctx, 0, c.ID, complaint.ReplyInput{Content: "平台已介入", Actor: admin}); err != nil {
		t.Fatal(err)
	}
	d, err := e.svc.Get(e.ctx, owner.ID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != model.ComplaintProcessing || len(d.Replies) != 2 || !d.CanHandle || d.ChannelName != ch.Name {
		t.Fatalf("回复后的详情不对：status=%d replies=%d can=%v", d.Status, len(d.Replies), d.CanHandle)
	}
	if d.Order == nil || d.Order.TradeNo != o.TradeNo || d.Order.PayAmount != "10.00" {
		t.Fatalf("详情应带订单摘要：%+v", d.Order)
	}

	// 完结：通知上游 + 本地置为已完成 + 时间线系统记录；重复完结幂等
	done, err := e.svc.Complete(e.ctx, 0, c.ID, admin)
	if err != nil || done.Status != model.ComplaintDone {
		t.Fatalf("完结失败：%+v %v", done, err)
	}
	if done, err = e.svc.Complete(e.ctx, owner.ID, c.ID, merchantActor); err != nil || done.Status != model.ComplaintDone {
		t.Fatalf("重复完结应幂等：%+v %v", done, err)
	}
	d, _ = e.svc.Get(e.ctx, 0, c.ID)
	if len(d.Replies) != 3 || d.Replies[2].AuthorType != model.AuthorSystem {
		t.Fatalf("完结应在时间线留下一条系统记录：%+v", d.Replies)
	}
	_, err = e.svc.Reply(e.ctx, 0, c.ID, complaint.ReplyInput{Content: "完结后再回复", Actor: admin})
	wantStatus(t, err, 422)

	// 上游已是完成状态：再同步不会把本地状态改回去
	if _, err := e.svc.Sync(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.byThird(ch.ID, third); got.Status != model.ComplaintDone {
		t.Fatalf("同步后应保持已完成：%d", got.Status)
	}
}

func TestReplyRejectedByUpstream(t *testing.T) {
	e := setup(t)
	third := tid("U")
	ch := e.channelWith(item{"third_id": third, "title": "上游先完结的投诉", "status": 0})
	if _, err := e.svc.Sync(e.ctx); err != nil {
		t.Fatal(err)
	}
	c := e.byThird(ch.ID, third)
	// 上游侧（例如在上游商户平台）先完结，本地仍是待处理
	raw, _ := json.Marshal([]item{{"third_id": third, "title": "上游先完结的投诉", "status": 0}})
	if err := mockPlugin.CompleteComplaint(e.ctx, &channel.Channel{ID: ch.ID, Config: map[string]string{"complaints": string(raw)}}, third); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.Reply(e.ctx, 0, c.ID, complaint.ReplyInput{Content: "上游会拒绝这条回复", Actor: admin})
	be := wantStatus(t, err, 422)
	if !strings.Contains(be.Msg, "已完结") {
		t.Fatalf("应展示上游的拒绝原因：%s", be.Msg)
	}
	d, _ := e.svc.Get(e.ctx, 0, c.ID)
	if len(d.Replies) != 0 || d.Status != model.ComplaintPending {
		t.Fatalf("上游拒绝时本地不应落回复：%+v", d)
	}

	// 通道停用后不能在线处理
	if _, err := store.ChannelUpdate(e.ctx, e.pool, ch.ID, store.Fields{"status": model.StatusOff}); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Complete(e.ctx, 0, c.ID, admin)
	wantStatus(t, err, 422)
	if d, _ = e.svc.Get(e.ctx, 0, c.ID); d.CanHandle {
		t.Fatal("通道停用后 can_handle 应为 false")
	}
}
