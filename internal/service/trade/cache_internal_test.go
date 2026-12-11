package trade

import (
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 修复前：加载读到旧行 → 后台改商户并失效 → 加载把旧行写回缓存，旧数据（如旧密钥、已停用的状态）再存活一个 TTL。
func TestMerchantCacheDiscardsLoadRacingInvalidation(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	s := New(Deps{Pool: pool, Secret: testutil.NewSecret(t)})
	m := testutil.NewMerchant(t, pool)

	fired := false
	s.testHookMerchantLoaded = func() {
		if fired {
			return
		}
		fired = true
		if _, err := pool.Exec(ctx, `UPDATE merchants SET qq = 'changed' WHERE id = $1`, m.ID); err != nil {
			t.Error(err)
		}
		s.InvalidateMerchant(ctx, m.ID)
	}
	if _, err := s.MerchantCred(ctx, m.ID); err != nil { // 本次请求拿到旧行可以接受
		t.Fatal(err)
	}
	c, err := s.MerchantCred(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Merchant.QQ != "changed" {
		t.Fatalf("失效之后不应读到被写回的旧数据：qq=%q", c.Merchant.QQ)
	}
}

// 修复前：缓存满 10 万条时整表清空，所有商户同时回源。
func TestMerchantCacheEvictsPartially(t *testing.T) {
	s := New(Deps{})
	now := time.Now()
	for i := int64(1); i <= maxCachedMerchants; i++ {
		s.merchants[i] = &merchantEntry{at: now, cred: &MerchantCred{Merchant: &model.Merchant{ID: i}}}
	}
	s.putMerchant(maxCachedMerchants+1, &merchantEntry{at: now}, s.merchantGen)
	n := len(s.merchants)
	if n < maxCachedMerchants*3/4 || n > maxCachedMerchants {
		t.Fatalf("满了之后应只淘汰一部分，剩余 %d", n)
	}
	if s.merchants[maxCachedMerchants+1] == nil {
		t.Fatal("新条目应写入")
	}
	// 过期条目优先淘汰
	s2 := New(Deps{})
	for i := int64(1); i <= maxCachedMerchants; i++ {
		at := now
		if i%2 == 0 {
			at = now.Add(-2 * CacheTTL)
		}
		s2.merchants[i] = &merchantEntry{at: at}
	}
	s2.putMerchant(0, &merchantEntry{at: now}, s2.merchantGen)
	for id, e := range s2.merchants {
		if id != 0 && time.Since(e.at) >= CacheTTL {
			t.Fatal("过期条目应先被淘汰")
		}
	}
}
