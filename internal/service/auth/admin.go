package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// AdminLoginInput 是管理员登录入参。
type AdminLoginInput struct {
	Username string
	Password string
	TOTPCode string // 开启二次验证的账号必填
	IP       string
	UA       string
}

// errBadCredentials 对「账号不存在 / 口令错误 / 账号被禁用」使用同一文案，避免泄露账号是否存在。
var errBadCredentials = model.Unauthorized("用户名或密码错误")

// AdminLogin 完成管理员登录的完整流程：锁定检查 → 口令校验（兼容 bcrypt 并自动升级为 argon2id）→
// 二次验证 → 失败计数/审计 → 创建会话。成功后由调用方 SetCookie(w, KindAdmin, token)。
//
// 可能返回的业务错误：ErrLoginLocked(429)、用户名或密码错误(401)、ErrNeedTOTP(401, 需再次提交并带上动态码)。
func (s *Service) AdminLogin(ctx context.Context, in AdminLoginInput) (token string, sess *Session, err error) {
	username := strings.TrimSpace(in.Username)
	if username == "" || in.Password == "" {
		return "", nil, model.BadRequest("请输入用户名和密码")
	}
	if len(username) > 64 || len(in.Password) > 256 {
		return "", nil, errBadCredentials
	}
	// 限速对象：客户端提交的用户名只落在「登录」用途里（见 throttle.go），碰不到二次验证等其它用途的计数。
	// 不可能是用户名的串（含冒号、空白、控制字符等）不按账号计数，只按来源计数。
	sub := LoginSubject(KindAdmin, username)
	shapeOK := loginNameOK(username)
	if !shapeOK {
		sub = SourceOnlySubject(KindAdmin)
	}
	if err := s.Check(ctx, sub, in.IP); err != nil {
		return "", nil, err
	}

	fail := func(adminID int64, reason string) error {
		res, ferr := s.Failed(ctx, sub, in.IP)
		if ferr != nil {
			s.d.Logger.ErrorContext(ctx, "auth: 登记登录失败出错", "err", ferr)
		}
		s.AuditAs(ctx, model.ActorAdmin, adminID, in.IP, ActionLoginFail, username, map[string]any{"reason": reason, "fails": res.Fails})
		if res.LockedFor > 0 {
			return lockedErr(res.LockedFor)
		}
		return errBadCredentials
	}

	if !shapeOK {
		DummyVerifyContext(ctx, in.Password)
		return "", nil, fail(0, "bad_account")
	}
	admin, err := store.AdminGetByUsername(ctx, s.d.Pool, username)
	if errors.Is(err, store.ErrNotFound) {
		DummyVerifyContext(ctx, in.Password)
		return "", nil, fail(0, "no_such_user")
	}
	if err != nil {
		return "", nil, fmt.Errorf("auth: 查询管理员失败：%w", err)
	}
	ok, rehash, err := VerifyPasswordContext(ctx, admin.PasswordHash, in.Password, "")
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return "", nil, fail(admin.ID, "bad_password")
	}
	if admin.Status != model.StatusOn {
		return "", nil, fail(admin.ID, "disabled")
	}
	if admin.TOTPEnabled {
		if strings.TrimSpace(in.TOTPCode) == "" {
			// 口令正确但缺动态码：不计失败，提示前端弹出二次验证
			return "", nil, model.ErrNeedTOTP
		}
		if d := s.TOTPLocked(ctx, KindAdmin, admin.ID); d > 0 {
			s.AuditAs(ctx, model.ActorAdmin, admin.ID, in.IP, ActionLoginFail, username, map[string]any{"reason": "totp_locked"})
			return "", nil, TOTPLockedErr(d)
		}
		if !s.TOTPVerifySealed(ctx, KindAdmin, admin.ID, admin.TOTPSecret, in.TOTPCode) {
			res, _ := s.Failed(ctx, sub, in.IP)
			s.AuditAs(ctx, model.ActorAdmin, admin.ID, in.IP, ActionLoginFail, username, map[string]any{"reason": "bad_totp", "fails": res.Fails})
			if d := s.TOTPLocked(ctx, KindAdmin, admin.ID); d > 0 {
				return "", nil, TOTPLockedErr(d)
			}
			if res.LockedFor > 0 {
				return "", nil, lockedErr(res.LockedFor)
			}
			return "", nil, model.Unauthorized("动态验证码错误")
		}
	}

	if err := s.Succeeded(ctx, sub, in.IP); err != nil {
		s.d.Logger.WarnContext(ctx, "auth: 清除登录失败计数出错", "err", err)
	}
	if rehash {
		if h, herr := HashPassword(in.Password); herr == nil {
			if _, uerr := store.AdminUpdate(ctx, s.d.Pool, admin.ID, store.Fields{"password_hash": h}); uerr != nil {
				s.d.Logger.WarnContext(ctx, "auth: 升级管理员口令哈希失败", "admin_id", admin.ID, "err", uerr)
			}
		}
	}
	token, sess, err = s.CreateSession(ctx, Session{
		Kind: KindAdmin, SubjectID: admin.ID, Name: admin.Username,
		IsSuper: admin.IsSuper, Perms: admin.Permissions, Ver: admin.SessionVersion, IP: in.IP, UA: in.UA,
	})
	if err != nil {
		return "", nil, err
	}
	if err := store.AdminTouchLogin(ctx, s.d.Pool, admin.ID, s.d.Now(), in.IP); err != nil {
		s.d.Logger.WarnContext(ctx, "auth: 记录管理员登录时间失败", "err", err)
	}
	s.AuditAs(ctx, model.ActorAdmin, admin.ID, in.IP, ActionLogin, username, nil)
	return token, sess, nil
}

// loginNameOK 判断一个串是否可能是登录名：可见 ASCII，且不含冒号与空白。
// 用户名规则是 3~32 位字母、数字或 _ . -，这里放宽一些以兼容历史数据，只排除明显不可能的输入。
func loginNameOK(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f || c == ':' {
			return false
		}
	}
	return s != ""
}

// AdminSetPassword 设置管理员口令并让其全部会话失效（CLI 重置、后台改密共用）：
// 会话版本号加一（即使 Redis 里的会话没删掉也不能再用），并吊销 Redis 里的会话。
func (s *Service) AdminSetPassword(ctx context.Context, adminID int64, newPassword string) error {
	if err := ValidatePassword(newPassword); err != nil {
		return err
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		hit, err := store.AdminUpdate(ctx, tx, adminID, store.Fields{"password_hash": hash})
		if err != nil {
			return fmt.Errorf("auth: 保存管理员口令失败：%w", err)
		}
		if !hit {
			return model.NotFound("管理员不存在")
		}
		_, err = store.AdminBumpSessionVersion(ctx, tx, adminID)
		return err
	})
	if err != nil {
		return err
	}
	if _, err := s.RevokeAll(ctx, KindAdmin, adminID); err != nil {
		// 口令已改；会话吊销失败必须让调用方知道
		return fmt.Errorf("auth: 口令已更新，但吊销旧会话失败：%w", err)
	}
	return nil
}

// AdminChangePassword 校验旧口令后修改口令（管理员自助改密），并吊销其全部会话。
func (s *Service) AdminChangePassword(ctx context.Context, adminID int64, oldPassword, newPassword string) error {
	admin, err := store.AdminGet(ctx, s.d.Pool, adminID)
	if errors.Is(err, store.ErrNotFound) {
		return model.NotFound("管理员不存在")
	}
	if err != nil {
		return err
	}
	if ok, _ := VerifyPassword(admin.PasswordHash, oldPassword, ""); !ok {
		return model.Rejected("原密码不正确")
	}
	return s.AdminSetPassword(ctx, adminID, newPassword)
}
