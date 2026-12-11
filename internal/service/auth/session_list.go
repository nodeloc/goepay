package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/redis/go-redis/v9"
)

// sessionIDLen 是对外展示的会话标识长度：令牌 SHA-256 的前 16 位十六进制（64 bit）。
// 它只用于「列举 / 下线某个会话」，无法反推出令牌，也不能用来冒充会话。
const sessionIDLen = 16

// SessionInfo 是会话的可展示摘要（不含令牌、CSRF 与权限快照）。
type SessionInfo struct {
	ID        string    `json:"id"`
	IP        string    `json:"ip"`
	UA        string    `json:"ua"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Current   bool      `json:"current"` // 是否为发起请求的会话
}

// SessionID 返回令牌对应的会话标识（与 SessionInfo.ID 同一算法）。
func SessionID(token string) string {
	if token == "" {
		return ""
	}
	return tokenHash(token)[:sessionIDLen]
}

// ListSessions 列出某主体当前有效的全部会话，按创建时间倒序；currentToken 非空时标记出当前会话。
// 顺带清理索引中已过期的条目。
func (s *Service) ListSessions(ctx context.Context, kind Kind, subjectID int64, currentToken string) ([]SessionInfo, error) {
	rdb := s.d.Cache.Client()
	idx := s.idxKey(kind, subjectID)
	hashes, err := rdb.SMembers(ctx, idx).Result()
	if err != nil {
		return nil, fmt.Errorf("auth: 读取会话列表失败：%w", err)
	}
	cur := ""
	if currentToken != "" {
		cur = tokenHash(currentToken)
	}
	now := s.d.Now()
	out := make([]SessionInfo, 0, len(hashes))
	for _, h := range hashes {
		data, err := rdb.Get(ctx, s.sessKey(kind, h)).Bytes()
		if errors.Is(err, redis.Nil) {
			_ = rdb.SRem(ctx, idx, h).Err()
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("auth: 读取会话失败：%w", err)
		}
		var sess Session
		if json.Unmarshal(data, &sess) != nil || sess.Kind != kind || sess.SubjectID != subjectID || !sess.ExpiresAt.After(now) {
			continue
		}
		if len(h) < sessionIDLen {
			continue
		}
		out = append(out, SessionInfo{
			ID: h[:sessionIDLen], IP: sess.IP, UA: sess.UA,
			CreatedAt: sess.CreatedAt, ExpiresAt: sess.ExpiresAt, Current: h == cur,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// RevokeSession 下线某主体的指定会话（id 为 SessionInfo.ID）。只会命中该主体自己的会话；返回是否命中。
func (s *Service) RevokeSession(ctx context.Context, kind Kind, subjectID int64, id string) (bool, error) {
	if len(id) != sessionIDLen {
		return false, nil
	}
	rdb := s.d.Cache.Client()
	idx := s.idxKey(kind, subjectID)
	hashes, err := rdb.SMembers(ctx, idx).Result()
	if err != nil {
		return false, fmt.Errorf("auth: 读取会话列表失败：%w", err)
	}
	for _, h := range hashes {
		if len(h) < sessionIDLen || h[:sessionIDLen] != id {
			continue
		}
		pipe := rdb.TxPipeline()
		del := pipe.Del(ctx, s.sessKey(kind, h))
		pipe.SRem(ctx, idx, h)
		if _, err := pipe.Exec(ctx); err != nil {
			return false, fmt.Errorf("auth: 下线会话失败：%w", err)
		}
		return del.Val() > 0, nil
	}
	return false, nil
}

// RevokeOthers 吊销某主体除 keepToken 之外的全部会话（自助改密、重置密钥等场景：当前会话保留，其它设备下线）。
// keepToken 为空时等价于 RevokeAll。返回吊销的会话数。
func (s *Service) RevokeOthers(ctx context.Context, kind Kind, subjectID int64, keepToken string) (int, error) {
	if keepToken == "" {
		return s.RevokeAll(ctx, kind, subjectID)
	}
	keep := tokenHash(keepToken)
	rdb := s.d.Cache.Client()
	idx := s.idxKey(kind, subjectID)
	hashes, err := rdb.SMembers(ctx, idx).Result()
	if err != nil {
		return 0, fmt.Errorf("auth: 吊销会话失败：%w", err)
	}
	keys := make([]string, 0, len(hashes))
	members := make([]any, 0, len(hashes))
	for _, h := range hashes {
		if h == keep {
			continue
		}
		keys = append(keys, s.sessKey(kind, h))
		members = append(members, h)
	}
	if len(keys) == 0 {
		return 0, nil
	}
	pipe := rdb.TxPipeline()
	pipe.Del(ctx, keys...)
	pipe.SRem(ctx, idx, members...)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, fmt.Errorf("auth: 吊销会话失败：%w", err)
	}
	return len(keys), nil
}
