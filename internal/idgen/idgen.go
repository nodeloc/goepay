// Package idgen 生成平台各类业务单号。
//
// 格式兼容易支付：yyyyMMddHHmmss + 5 位数字，共 19 位，时区 Asia/Shanghai。
// 后 5 位若用纯随机数，同秒下单有碰撞概率；这里优先用 Redis 的「每秒序列」保证同秒不重复：
//
//   - 每秒一个计数 key，序列从随机起点开始环形递增（外部无法由单号推算当秒交易量）；
//   - 一秒内超过 100000 个时借用后面的秒（单号上的时间略超前于真实时间，仍保持唯一）；
//   - Redis 不可用或借用仍失败时降级为 crypto/rand 随机数——此时不保证唯一，
//     调用方必须依赖主键/唯一索引冲突后重新取号重试（建议最多 3 次）。
//
// 不同单号种类（订单/退款/代付/批次）各用独立的序列空间。
package idgen

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/nodeloc/goepay/internal/cache"
)

const (
	seqSpace   = 100000 // 5 位序列空间
	maxBorrow  = 5      // 最多向后借用的秒数
	keyTTL     = 15 * time.Second
	timeLayout = "20060102150405"
)

// Location 是业务时区（Asia/Shanghai，无夏令时，等价于固定 UTC+8）。
var Location = time.FixedZone("Asia/Shanghai", 8*3600)

// seqScript 原子地取得某秒的下一个序号。返回 {本秒第几个(从1起), 随机起点}。
var seqScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
redis.call('SET', KEYS[2], ARGV[1], 'PX', ARGV[2], 'NX')
return {n, tonumber(redis.call('GET', KEYS[2]))}`)

// Generator 是单号生成器，可并发使用。
type Generator struct {
	cache *cache.Cache // 可为 nil：始终走随机降级
	now   func() time.Time
}

// New 创建生成器。c 为 nil 时退化为纯随机（测试或 Redis 缺席时）。
func New(c *cache.Cache) *Generator {
	return &Generator{cache: c, now: time.Now}
}

// WithClock 返回使用指定时钟的副本（测试用）。
func (g *Generator) WithClock(now func() time.Time) *Generator {
	return &Generator{cache: g.cache, now: now}
}

// TradeNo 生成平台订单号（orders.trade_no）。
func (g *Generator) TradeNo(ctx context.Context) string { return g.next(ctx, "t") }

// RefundNo 生成退款单号（refunds.refund_no）。
func (g *Generator) RefundNo(ctx context.Context) string { return g.next(ctx, "r") }

// BizNo 生成代付/转账单号（transfers.biz_no）。
func (g *Generator) BizNo(ctx context.Context) string { return g.next(ctx, "b") }

// BatchNo 生成结算批次号（settle_batches.batch_no）。
func (g *Generator) BatchNo(ctx context.Context) string { return g.next(ctx, "s") }

func (g *Generator) next(ctx context.Context, kind string) string {
	base := g.now().In(Location)
	if g.cache != nil {
		for i := 0; i <= maxBorrow; i++ {
			ts := base.Add(time.Duration(i) * time.Second).Format(timeLayout)
			seq, ok := g.redisSeq(ctx, kind, ts)
			if !ok {
				break // Redis 故障：直接降级
			}
			if seq >= 0 {
				return ts + pad5(seq)
			}
			// 该秒已用尽，借用下一秒
		}
	}
	return base.Format(timeLayout) + pad5(randomSeq())
}

// redisSeq 返回 (序号, true)；该秒序列已用尽返回 (-1, true)；Redis 出错返回 (0, false)。
func (g *Generator) redisSeq(ctx context.Context, kind, ts string) (int, bool) {
	keys := []string{g.cache.Key("idgen:" + kind + ":" + ts), g.cache.Key("idgen:" + kind + ":" + ts + ":s")}
	res, err := seqScript.Run(ctx, g.cache.Client(), keys, randomSeq(), keyTTL.Milliseconds()).Int64Slice()
	if err != nil || len(res) != 2 {
		return 0, false
	}
	n, start := res[0], res[1]
	if n > seqSpace {
		return -1, true
	}
	return int((start + n - 1) % seqSpace), true
}

func randomSeq() int {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 在受支持的平台上不会失败；万一失败退回时间纳秒，唯一性仍由调用方的主键冲突重试兜底
		return int(time.Now().UnixNano() % seqSpace)
	}
	return int(binary.BigEndian.Uint64(b[:]) % seqSpace)
}

func pad5(n int) string {
	s := strconv.Itoa(n)
	for len(s) < 5 {
		s = "0" + s
	}
	return s
}

// ParseTime 从单号前 14 位解析出时间（Asia/Shanghai）。
func ParseTime(no string) (time.Time, bool) {
	if len(no) < 14 {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation(timeLayout, no[:14], Location)
	return t, err == nil
}
