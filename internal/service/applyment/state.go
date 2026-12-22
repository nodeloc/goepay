package applyment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/store"
)

// 授权回调的 state。
//
// 回调入口没有登录态，谁带来有效的 state，授权结果就写进哪张申请——它决定了之后的货款进谁的账户。所以 state：
//   - 只在已登录并通过密码验证的操作（提交、获取链接、重新授权）里签发，30 分钟有效；
//   - 是一次性随机串，回调时原子核销；同一张申请重新签发后，之前的链接立即失效；
//   - 记下签发时申请的归属与状态：只有「已完成」时签发的（即明确发起的重新授权）才能更新已完成的申请。
//
// Redis 只保存 state 的 SHA-256；Redis 不可用时不签发、也不接受回调。

const stateTTL = 30 * time.Minute

// stateGrant 是一次签发的内容。
type stateGrant struct {
	ApplyNo    string `json:"n"`
	MerchantID int64  `json:"m"`
	Reauth     bool   `json:"r,omitempty"` // 签发时申请已完成：明确发起的重新授权
	ActorType  int16  `json:"t"`           // 签发者（审计用）
	ActorID    int64  `json:"a"`
}

func stateHash(state string) string {
	sum := sha256.Sum256([]byte("applyment-state|" + state))
	return hex.EncodeToString(sum[:])
}

func stateKey(hash string) string       { return "apply:state:" + hash }
func stateCurKey(applyNo string) string { return "apply:state-cur:" + applyNo }

// issueState 为申请签发新的 state，之前签发的随即失效。
func (s *Service) issueState(ctx context.Context, applyNo string) (string, error) {
	a, err := store.ApplyMerchantGetByNo(ctx, s.d.Pool, applyNo)
	if err != nil {
		return "", err
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	state := applyNo + "." + hex.EncodeToString(b)
	g := stateGrant{ApplyNo: applyNo, MerchantID: a.MerchantID, Reauth: a.Status == model.ApplyFinished, ActorType: model.ActorSystem}
	if sess := auth.SessionFrom(ctx); sess != nil {
		g.ActorType, g.ActorID = sess.Kind.ActorType(), sess.SubjectID
	}
	raw, err := json.Marshal(g)
	if err != nil {
		return "", err
	}
	hash := stateHash(state)
	if err := s.d.Cache.Set(ctx, stateKey(hash), string(raw), stateTTL); err != nil {
		return "", fmt.Errorf("applyment: 保存授权标识失败：%w", err)
	}
	if err := s.d.Cache.Set(ctx, stateCurKey(applyNo), hash, stateTTL); err != nil {
		return "", fmt.Errorf("applyment: 保存授权标识失败：%w", err)
	}
	return state, nil
}

// takeState 原子核销 state；无效、过期、用过、已被新链接取代或 Redis 不可用时返回 nil。
func (s *Service) takeState(ctx context.Context, state string) *stateGrant {
	no, nonce, ok := strings.Cut(state, ".")
	if !ok || no == "" || len(no) > 64 || len(nonce) != 48 {
		return nil
	}
	hash := stateHash(state)
	raw, err := s.d.Cache.Client().GetDel(ctx, s.d.Cache.Key(stateKey(hash))).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			s.d.Logger.ErrorContext(ctx, "applyment: 读取授权标识失败", "err", err.Error())
		}
		return nil
	}
	cur, ok, err := s.d.Cache.Get(ctx, stateCurKey(no))
	if err != nil || !ok || cur != hash {
		return nil
	}
	var g stateGrant
	if json.Unmarshal(raw, &g) != nil || g.ApplyNo != no {
		return nil
	}
	return &g
}
