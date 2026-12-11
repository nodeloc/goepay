package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
)

// 审计动作：系统模块。
const (
	actConfigUpdate    = "system.config.update"
	actConfigClear     = "system.config.clear"
	actPlatformKeyRegn = "system.platform_key.regenerate"
	actAnnounceSave    = "announcement.save"
	actAnnounceDelete  = "announcement.delete"
	actAdminCreate     = "admin.create"
	actAdminUpdate     = "admin.update"
	actAdminDelete     = "admin.delete"
	actAdminPassword   = "admin.password.reset"
	actAdminKick       = "admin.kick"
	actAdminTOTPReset  = "admin.totp.reset"
	actJobUpdate       = "job.update"
	actJobRun          = "job.run"
)

// Version 是对外展示的程序版本。由 cmd 在启动时赋值（构建时经 -ldflags 注入）；
// 留空时回落到 Go 构建信息里的模块版本。
var Version = ""

// startedAt 记录进程（本包）加载时间，用于系统信息页展示运行时长。
var startedAt = time.Now()

// ---------------------------------------------------------------- 系统设置

type settingGroup struct {
	Name  string         `json:"name"`
	Items []sysconf.Item `json:"items"`
}

// GET /settings 按注册顺序分组返回全部可见配置项。密文项的 value 恒为空串，只给出 is_set。
func (h *handler) settingList(w http.ResponseWriter, r *http.Request) {
	items := h.a.Conf.Items(r.Context())
	groups := make([]settingGroup, 0, 12)
	idx := map[string]int{}
	for _, it := range items {
		i, ok := idx[it.Group]
		if !ok {
			i = len(groups)
			idx[it.Group] = i
			groups = append(groups, settingGroup{Name: it.Group})
		}
		groups[i].Items = append(groups[i].Items, it)
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.OK(w, map[string]any{"groups": groups})
}

// settingValue 把请求里的 JSON 值（字符串 / 数字 / 布尔）转成配置的存储字符串。
func settingValue(raw json.RawMessage) (string, error) {
	var v any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	switch x := v.(type) {
	case nil:
		return "", nil
	case string:
		return x, nil
	case json.Number:
		return x.String(), nil
	case bool:
		if x {
			return "1", nil
		}
		return "0", nil
	}
	return "", errors.New("unsupported value")
}

// settingDef 取一个允许在设置页维护的配置项定义；密文项与 SuperOnly 项（与密钥成对使用的地址、账号、公钥，
// 以及站点地址、审计保留期、资金与登录方式开关等高危项）只允许超级管理员修改。
func settingDef(r *http.Request, key string) (sysconf.Def, error) {
	d, ok := sysconf.Lookup(key)
	if !ok || d.Hidden {
		return d, model.BadRequest("未知的配置项：%s", key)
	}
	if d.Secret && !me(r).IsSuper {
		return d, model.Forbidden("密钥类配置只有超级管理员可以修改：%s", d.Title)
	}
	if d.SuperOnly && !me(r).IsSuper {
		return d, model.Forbidden("该配置只有超级管理员可以修改：%s", d.Title)
	}
	return d, nil
}

// PUT /settings {values:{key:value}} 批量保存；按类型校验，密文项提交空串表示不修改。
func (h *handler) settingSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Values map[string]json.RawMessage `json:"values"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if len(in.Values) == 0 {
		httpx.Fail(w, r, model.BadRequest("没有要保存的配置"))
		return
	}
	kv := make(map[string]string, len(in.Values))
	keys := make([]string, 0, len(in.Values))
	plain := map[string]string{}
	for k, raw := range in.Values {
		if d, ok := sysconf.Lookup(k); ok && d.SuperOnly && !d.Hidden && !me(r).IsSuper {
			// 普通管理员整组保存时会带上未改动的超管项：值没变就忽略，变了才拒绝
			if v, err := settingValue(raw); err == nil && strings.TrimSpace(v) == strings.TrimSpace(h.a.Conf.GetString(r.Context(), k)) {
				continue
			}
		}
		d, err := settingDef(r, k)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		v, err := settingValue(raw)
		if err != nil {
			httpx.Fail(w, r, model.BadRequest("「%s」的值格式不正确", d.Title))
			return
		}
		if err := h.checkSettingValue(r, d, v); err != nil {
			httpx.Fail(w, r, err)
			return
		}
		kv[k] = v
		if d.Secret {
			if strings.TrimSpace(v) == "" {
				continue // 不修改
			}
		} else {
			plain[k] = truncate(v, 200)
		}
		keys = append(keys, k)
	}
	oldSite := h.a.Conf.GetString(r.Context(), sysconf.KeySiteURL)
	if err := h.a.Conf.SetMany(r.Context(), kv); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sort.Strings(keys)
	// 审计只记录键名与非密文项的新值
	h.audit(r, actConfigUpdate, "", map[string]any{"keys": keys, "values": plain})
	// 站点地址决定支付页、回调、邮件里的链接指向哪里：变更时通知全体管理员
	if _, ok := kv[sysconf.KeySiteURL]; ok {
		if now := h.a.Conf.GetString(r.Context(), sysconf.KeySiteURL); now != oldSite {
			h.a.SecurityAlert(r.Context(), app.SecurityNotice{
				Action: "修改站点地址", Target: "系统设置", Operator: me(r).Name, IP: httpx.ClientIP(r),
				Detail: fmt.Sprintf("站点地址由 %q 改为 %q；支付页、异步通知与邮件中的链接将使用新地址", oldSite, now),
			})
		}
	}
	h.settingList(w, r)
}

// checkSettingValue 做依赖运行环境的校验（类型与格式由 sysconf 自己校验）：生产环境的站点地址必须是 https。
func (h *handler) checkSettingValue(r *http.Request, d sysconf.Def, v string) error {
	if d.Key == sysconf.KeySiteURL && h.a.Cfg.IsProd() {
		if v = strings.TrimSpace(v); v != "" && !strings.HasPrefix(strings.ToLower(v), "https://") {
			return model.BadRequest("生产环境的「%s」必须以 https:// 开头", d.Title)
		}
	}
	return nil
}

// DELETE /settings/{key} 清除配置项（恢复默认值；密文项即清空）。
func (h *handler) settingClear(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")
	if _, err := settingDef(r, key); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Conf.Clear(r.Context(), key); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actConfigClear, key, nil)
	httpx.OK(w, nil)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 { // 不切断 UTF-8 字符
		cut--
	}
	return s[:cut] + "…"
}

// ---------------------------------------------------------------- 平台密钥

// keyFingerprint 是公钥的短指纹（SHA-256 前 8 字节），方便在审计日志与页面上核对是否同一把密钥。
func keyFingerprint(pub string) string {
	if pub == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(pub))
	return hex.EncodeToString(sum[:8])
}

func (h *handler) platformKeyData(r *http.Request) map[string]any {
	pub := h.a.Conf.PlatformPublicKey(r.Context())
	pem := ""
	if pub != "" {
		pem, _ = sign.ToPEM(pub, "PUBLIC KEY")
	}
	return map[string]any{
		"is_set":         pub != "",
		"public_key":     pub,
		"public_key_pem": pem,
		"fingerprint":    keyFingerprint(pub),
	}
}

// GET /platform-key 平台 RSA 公钥（商户用它验证平台回调签名）。私钥永不出库。
func (h *handler) platformKey(w http.ResponseWriter, r *http.Request) {
	httpx.OK(w, h.platformKeyData(r))
}

// platformKeyConfirm 是重新生成平台密钥时必须原样输入的确认词。
const platformKeyConfirm = "REGENERATE"

// POST /platform-key/regenerate {password, confirm} 重新生成平台密钥对。
// 仅超级管理员；需要再次输入登录密码并填写确认词。更换后所有商户都要更新平台公钥，否则回调验签失败。
func (h *handler) platformKeyRegenerate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
		Confirm  string `json:"confirm"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if strings.TrimSpace(in.Confirm) != platformKeyConfirm {
		httpx.Fail(w, r, model.BadRequest("请输入确认词 %s 以确认重新生成平台密钥", platformKeyConfirm))
		return
	}
	if _, err := h.verifyMyPassword(r, in.Password); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	old := h.a.Conf.PlatformPublicKey(r.Context())
	priv, pub, err := sign.GenerateKeyPair(2048)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Conf.SetPlatformKeys(r.Context(), priv, pub); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	data := h.platformKeyData(r)
	h.audit(r, actPlatformKeyRegn, "", map[string]any{"old_fingerprint": keyFingerprint(old), "new_fingerprint": data["fingerprint"]})
	httpx.OK(w, data)
}

// ---------------------------------------------------------------- 公告

var colorRe = regexp.MustCompile(`^(#[0-9a-fA-F]{3,8}|[a-zA-Z]{1,20})$`)

type announcementInput struct {
	Content *string `json:"content"`
	Color   *string `json:"color"`
	Sort    *int    `json:"sort"`
	Status  *int16  `json:"status"`
}

func (in *announcementInput) fields(create bool) (store.Fields, error) {
	f := store.Fields{}
	if in.Content != nil || create {
		c := ""
		if in.Content != nil {
			c = strings.TrimSpace(*in.Content)
		}
		if c == "" {
			return nil, model.BadRequest("公告内容不能为空")
		}
		if len(c) > 5000 {
			return nil, model.BadRequest("公告内容过长")
		}
		f["content"] = c
	}
	if in.Color != nil {
		c := strings.TrimSpace(*in.Color)
		if c != "" && !colorRe.MatchString(c) {
			return nil, model.BadRequest("颜色格式不正确，应为 #RRGGBB 或颜色名")
		}
		f["color"] = c
	}
	if in.Sort != nil {
		if *in.Sort < -9999 || *in.Sort > 9999 {
			return nil, model.BadRequest("排序值超出范围")
		}
		f["sort"] = *in.Sort
	}
	if in.Status != nil {
		if !validStatus(*in.Status) {
			return nil, model.BadRequest("状态取值无效")
		}
		f["status"] = *in.Status
	}
	return f, nil
}

// GET /announcements
func (h *handler) announcementList(w http.ResponseWriter, r *http.Request) {
	list, err := store.AnnouncementList(r.Context(), h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": orEmpty(list)})
}

// POST /announcements
func (h *handler) announcementCreate(w http.ResponseWriter, r *http.Request) {
	var in announcementInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f, err := in.fields(true)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a := &model.Announcement{Content: f["content"].(string), Status: model.StatusOn}
	if v, ok := f["color"]; ok {
		a.Color = v.(string)
	}
	if v, ok := f["sort"]; ok {
		a.Sort = v.(int)
	}
	if v, ok := f["status"]; ok {
		a.Status = v.(int16)
	}
	if err := store.AnnouncementInsert(r.Context(), h.a.Pool, a); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actAnnounceSave, idStr(a.ID), map[string]any{"create": true})
	httpx.OK(w, a)
}

// PUT /announcements/{id}
func (h *handler) announcementUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in announcementInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f, err := in.fields(false)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if len(f) > 0 {
		hit, err := store.AnnouncementUpdate(r.Context(), h.a.Pool, id, f)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		if !hit {
			httpx.Fail(w, r, model.NotFound("公告不存在"))
			return
		}
	}
	a, err := store.AnnouncementGet(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "公告不存在"))
		return
	}
	h.audit(r, actAnnounceSave, idStr(id), nil)
	httpx.OK(w, a)
}

// DELETE /announcements/{id}
func (h *handler) announcementDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	hit, err := store.AnnouncementDelete(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !hit {
		httpx.Fail(w, r, model.NotFound("公告不存在"))
		return
	}
	h.audit(r, actAnnounceDelete, idStr(id), nil)
	httpx.OK(w, nil)
}

// ---------------------------------------------------------------- 管理员

var adminNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,32}$`)

type adminItem struct {
	model.AdminUser
	StatusName   string `json:"status_name"`
	SessionCount int    `json:"session_count"`
	IsMe         bool   `json:"is_me"`
}

func (h *handler) toAdminItem(r *http.Request, a *model.AdminUser) adminItem {
	it := adminItem{AdminUser: *a, IsMe: a.ID == me(r).SubjectID}
	if it.Permissions == nil {
		it.Permissions = []string{}
	}
	it.StatusName = "正常"
	if a.Status != model.StatusOn {
		it.StatusName = "已停用"
	}
	if list, err := h.a.Auth.ListSessions(r.Context(), auth.KindAdmin, a.ID, ""); err == nil {
		it.SessionCount = len(list)
	}
	return it
}

// GET /admins
func (h *handler) adminList(w http.ResponseWriter, r *http.Request) {
	list, err := store.AdminList(r.Context(), h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]adminItem, 0, len(list))
	for i := range list {
		items = append(items, h.toAdminItem(r, &list[i]))
	}
	httpx.OK(w, map[string]any{"items": items})
}

// GET /perms 权限点字典（管理员编辑页的勾选框）。
func (h *handler) permList(w http.ResponseWriter, r *http.Request) {
	httpx.OK(w, map[string]any{"items": model.AllPerms()})
}

type adminInput struct {
	Username    *string   `json:"username"`
	Password    *string   `json:"password"`
	IsSuper     *bool     `json:"is_super"`
	Permissions *[]string `json:"permissions"`
	Status      *int16    `json:"status"`
}

// cleanPerms 去重并校验权限点列表。
func cleanPerms(perms []string) ([]string, error) {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	if bad := model.InvalidPerms(out); len(bad) > 0 {
		return nil, model.BadRequest("未知的权限点：%s", strings.Join(bad, "、"))
	}
	sort.Strings(out)
	return out, nil
}

// POST /admins
func (h *handler) adminCreate(w http.ResponseWriter, r *http.Request) {
	var in adminInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a := &model.AdminUser{Status: model.StatusOn, Permissions: []string{}}
	if in.Username != nil {
		a.Username = strings.TrimSpace(*in.Username)
	}
	if !adminNameRe.MatchString(a.Username) {
		httpx.Fail(w, r, model.BadRequest("用户名应为 3~32 位字母、数字或 _ . -"))
		return
	}
	if in.Password == nil {
		httpx.Fail(w, r, model.BadRequest("请设置登录密码"))
		return
	}
	if err := auth.ValidatePassword(*in.Password); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	hash, err := auth.HashPassword(*in.Password)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a.PasswordHash = hash
	if in.IsSuper != nil {
		a.IsSuper = *in.IsSuper
	}
	if in.Permissions != nil {
		if a.Permissions, err = cleanPerms(*in.Permissions); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}
	if in.Status != nil {
		if !validStatus(*in.Status) {
			httpx.Fail(w, r, model.BadRequest("状态取值无效"))
			return
		}
		a.Status = *in.Status
	}
	// 账号与审计同一事务：审计写不进去，账号也不会建出来
	err = db.InTx(r.Context(), h.a.Pool, func(tx pgx.Tx) error {
		if err := store.AdminInsert(r.Context(), tx, a); err != nil {
			return uniqueErr(err, "用户名已存在")
		}
		return h.auditTx(r, tx, actAdminCreate, a.Username, map[string]any{"id": a.ID, "is_super": a.IsSuper, "permissions": a.Permissions})
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if a.IsSuper {
		h.adminAlert(r, "新增超级管理员", a.Username, "新建的管理员账号拥有全部权限")
	}
	httpx.OK(w, h.toAdminItem(r, a))
}

// errLastSuper 在操作会导致没有任何启用的超级管理员时返回。
var errLastSuper = model.Rejected("至少需要保留一个启用的超级管理员")

// PUT /admins/{id} 修改用户名、是否超管、权限、状态。权限或状态变化后吊销其全部会话（会话里的权限是登录时快照）。
func (h *handler) adminUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in adminInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Password != nil {
		httpx.Fail(w, r, model.BadRequest("修改密码请使用重置密码接口"))
		return
	}
	self := id == me(r).SubjectID
	f := store.Fields{}
	revoke := false
	if in.Username != nil {
		name := strings.TrimSpace(*in.Username)
		if !adminNameRe.MatchString(name) {
			httpx.Fail(w, r, model.BadRequest("用户名应为 3~32 位字母、数字或 _ . -"))
			return
		}
		f["username"] = name
	}
	if in.Permissions != nil {
		perms, err := cleanPerms(*in.Permissions)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		f["permissions"] = perms
		revoke = true
	}
	if in.IsSuper != nil {
		if self && !*in.IsSuper {
			httpx.Fail(w, r, model.Rejected("不能取消自己的超级管理员身份"))
			return
		}
		f["is_super"] = *in.IsSuper
		revoke = true
	}
	if in.Status != nil {
		if !validStatus(*in.Status) {
			httpx.Fail(w, r, model.BadRequest("状态取值无效"))
			return
		}
		if self && *in.Status != model.StatusOn {
			httpx.Fail(w, r, model.Rejected("不能停用自己的账号"))
			return
		}
		f["status"] = *in.Status
		revoke = true
	}
	if len(f) == 0 {
		httpx.Fail(w, r, model.BadRequest("没有要修改的内容"))
		return
	}
	var before, after *model.AdminUser
	err = db.InTx(r.Context(), h.a.Pool, func(tx pgx.Tx) error {
		if err := store.AdminsLock(r.Context(), tx); err != nil {
			return err
		}
		var err error
		if before, err = store.AdminGet(r.Context(), tx, id); err != nil {
			return notFound(err, "管理员不存在")
		}
		if _, err := store.AdminUpdate(r.Context(), tx, id, f); err != nil {
			return uniqueErr(err, "用户名已存在")
		}
		if after, err = store.AdminGet(r.Context(), tx, id); err != nil {
			return err
		}
		n, err := store.AdminCount(r.Context(), tx, true)
		if err != nil {
			return err
		}
		if n == 0 {
			return errLastSuper
		}
		// 审计与改动同一事务：审计写不进去，权限改动也不生效
		return h.auditTx(r, tx, actAdminUpdate, after.Username, map[string]any{
			"id": id,
			"before": map[string]any{
				"username": before.Username, "is_super": before.IsSuper, "status": before.Status, "permissions": before.Permissions,
			},
			"after": map[string]any{
				"username": after.Username, "is_super": after.IsSuper, "status": after.Status, "permissions": after.Permissions,
			},
		})
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	// 自己的会话不吊销（自己只能改用户名与权限列表，超管的权限列表不起作用）
	if revoke && !self {
		if _, err := h.a.Auth.RevokeAll(r.Context(), auth.KindAdmin, id); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}
	if after.IsSuper && !before.IsSuper {
		h.adminAlert(r, "授予超级管理员", after.Username, "该管理员账号被提升为超级管理员")
	}
	httpx.OK(w, h.toAdminItem(r, after))
}

// adminAlert 登记一条「安全告警」管理员通知：出现新的超级管理员时让全体管理员知道（只是通知，不影响本次操作）。
func (h *handler) adminAlert(r *http.Request, action, username, detail string) {
	h.a.SecurityAlert(r.Context(), app.SecurityNotice{
		Action: action, Target: "管理员 " + username, Operator: me(r).Name, IP: httpx.ClientIP(r), Detail: detail,
	})
}

// loadOtherAdmin 读取路径里的管理员；不允许对自己执行（自己的操作走个人中心）。
func (h *handler) loadOtherAdmin(r *http.Request, selfMsg string) (*model.AdminUser, error) {
	id, err := pathInt64(r, "id")
	if err != nil {
		return nil, err
	}
	if id == me(r).SubjectID {
		return nil, model.Rejected("%s", selfMsg)
	}
	a, err := store.AdminGet(r.Context(), h.a.Pool, id)
	if err != nil {
		return nil, notFound(err, "管理员不存在")
	}
	return a, nil
}

// DELETE /admins/{id}
func (h *handler) adminDelete(w http.ResponseWriter, r *http.Request) {
	a, err := h.loadOtherAdmin(r, "不能删除自己的账号")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	err = db.InTx(r.Context(), h.a.Pool, func(tx pgx.Tx) error {
		if err := store.AdminsLock(r.Context(), tx); err != nil {
			return err
		}
		hit, err := store.AdminDelete(r.Context(), tx, a.ID)
		if err != nil {
			return err
		}
		if !hit {
			return model.NotFound("管理员不存在")
		}
		n, err := store.AdminCount(r.Context(), tx, true)
		if err != nil {
			return err
		}
		if n == 0 {
			return errLastSuper
		}
		// 审计与删除同一事务
		return h.auditTx(r, tx, actAdminDelete, a.Username, map[string]any{"id": a.ID, "is_super": a.IsSuper})
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	// 账号已删除：RequireAdmin 查不到记录，它的会话已经不能再用；这里再清掉 Redis 里的会话。
	// 清理失败要让操作者知道（补一条审计并返回错误），而不是静默。
	if _, err := h.a.Auth.RevokeAll(r.Context(), auth.KindAdmin, a.ID); err != nil {
		h.audit(r, actAdminDelete, a.Username, map[string]any{"id": a.ID, "is_super": a.IsSuper, "revoke_failed": true})
		httpx.Fail(w, r, fmt.Errorf("admin: 管理员已删除，但吊销其会话失败：%w", err))
		return
	}
	httpx.OK(w, nil)
}

// POST /admins/{id}/reset-password {password?} 重置他人密码并吊销其全部会话；不传 password 时生成随机密码并一次性返回。
func (h *handler) adminResetPassword(w http.ResponseWriter, r *http.Request) {
	a, err := h.loadOtherAdmin(r, "修改自己的密码请使用个人中心的修改密码")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	generated := false
	if in.Password == "" {
		if in.Password, err = randomPassword(); err != nil {
			httpx.Fail(w, r, err)
			return
		}
		generated = true
	} else if err := auth.ValidatePassword(in.Password); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	// 与 auth.AdminSetPassword 相同的步骤（换口令 + 会话版本号加一），只是把审计放进同一个事务：
	// 审计写不进去，口令就不会被换掉
	err = db.InTx(r.Context(), h.a.Pool, func(tx pgx.Tx) error {
		hit, err := store.AdminUpdate(r.Context(), tx, a.ID, store.Fields{"password_hash": hash})
		if err != nil {
			return err
		}
		if !hit {
			return model.NotFound("管理员不存在")
		}
		if _, err := store.AdminBumpSessionVersion(r.Context(), tx, a.ID); err != nil {
			return err
		}
		return h.auditTx(r, tx, actAdminPassword, a.Username, map[string]any{"id": a.ID, "generated": generated})
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := h.a.Auth.RevokeAll(r.Context(), auth.KindAdmin, a.ID); err != nil {
		// 口令已改、会话版本号已变（旧会话过不了 RequireAdmin）；Redis 里的清理失败仍要让操作者知道
		httpx.Fail(w, r, fmt.Errorf("admin: 口令已重置，但吊销其会话失败：%w", err))
		return
	}
	_ = h.a.Auth.Unlock(r.Context(), auth.KindAdmin, strings.ToLower(a.Username))
	_ = h.a.Auth.UnlockSubject(r.Context(), auth.ReauthSubject(auth.KindAdmin, a.ID)) // 二次验证的计数单独成域，一并清除
	data := map[string]any{"generated": generated}
	if generated {
		data["password"] = in.Password
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.OK(w, data)
}

// POST /admins/{id}/kick 强制下线。
func (h *handler) adminKick(w http.ResponseWriter, r *http.Request) {
	a, err := h.loadOtherAdmin(r, "下线自己请使用退出登录")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	n, err := h.a.Auth.RevokeAll(r.Context(), auth.KindAdmin, a.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actAdminKick, a.Username, map[string]any{"id": a.ID, "sessions": n})
	httpx.OK(w, map[string]any{"revoked": n})
}

// POST /admins/{id}/reset-totp 清除他人的二次验证（设备丢失时由超管处理），并吊销其全部会话。
func (h *handler) adminResetTOTP(w http.ResponseWriter, r *http.Request) {
	a, err := h.loadOtherAdmin(r, "关闭自己的二次验证请使用个人中心")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	err = db.InTx(r.Context(), h.a.Pool, func(tx pgx.Tx) error {
		if _, err := store.AdminUpdate(r.Context(), tx, a.ID, store.Fields{"totp_secret": nil, "totp_enabled": false}); err != nil {
			return err
		}
		if _, err := store.AdminBumpSessionVersion(r.Context(), tx, a.ID); err != nil {
			return err
		}
		// 审计与改动同一事务
		return h.auditTx(r, tx, actAdminTOTPReset, a.Username, map[string]any{"id": a.ID, "was_enabled": a.TOTPEnabled})
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := h.a.Auth.RevokeAll(r.Context(), auth.KindAdmin, a.ID); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, nil)
}

// ---------------------------------------------------------------- 操作日志

type auditItem struct {
	model.AuditLog
	ActorTypeName string `json:"actor_type_name"`
	ActorName     string `json:"actor_name"`
}

// GET /audit-logs 操作日志。筛选：actor_type、actor_id、action（以 % 结尾按前缀）、target、from/to。
// 不指定操作者时默认只看最近 7 天。
func (h *handler) auditList(w http.ResponseWriter, r *http.Request) {
	p := httpx.ParsePage(r)
	f := store.AuditFilter{
		Action: httpx.QueryString(r, "action"),
		Target: httpx.QueryString(r, "target"),
	}
	f.ActorType = httpx.QueryInt16Ptr(r, "actor_type")
	f.ActorID = httpx.QueryInt64(r, "actor_id", 0)
	f.Created = httpx.QueryTimeRange(r, "from", "to")
	if f.ActorType == nil || f.ActorID == 0 {
		f.Created = h.defaultRange(f.Created, 7)
	}
	list, total, err := store.AuditList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	admins := map[int64]string{}
	var merchantIDs []int64
	needAdmins := false
	for i := range list {
		switch list[i].ActorType {
		case model.ActorAdmin:
			needAdmins = true
		case model.ActorMerchant:
			merchantIDs = append(merchantIDs, list[i].ActorID)
		}
	}
	if needAdmins {
		all, err := store.AdminList(r.Context(), h.a.Pool)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		for _, a := range all {
			admins[a.ID] = a.Username
		}
	}
	rf, err := h.loadRefs(r.Context(), merchantIDs)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]auditItem, 0, len(list))
	for i := range list {
		it := auditItem{AuditLog: list[i], ActorTypeName: model.ActorTypeName(list[i].ActorType)}
		switch list[i].ActorType {
		case model.ActorAdmin:
			if it.ActorName = admins[list[i].ActorID]; it.ActorName == "" && list[i].ActorID != 0 {
				it.ActorName = "管理员 #" + idStr(list[i].ActorID) + "（已删除）"
			}
		case model.ActorMerchant:
			it.ActorName = rf.merchantName(list[i].ActorID)
		default:
			it.ActorName = "系统"
		}
		items = append(items, it)
	}
	httpx.Paged(w, items, total, p)
}

// ---------------------------------------------------------------- 定时任务

type jobItem struct {
	model.Job
	LastStatusName string `json:"last_status_name"`
}

func toJobItem(j *model.Job) jobItem {
	return jobItem{Job: *j, LastStatusName: model.JobStatusName(j.LastStatus)}
}

// GET /jobs
func (h *handler) jobList(w http.ResponseWriter, r *http.Request) {
	list, err := store.JobList(r.Context(), h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]jobItem, 0, len(list))
	for i := range list {
		items = append(items, toJobItem(&list[i]))
	}
	httpx.OK(w, map[string]any{"items": items})
}

// jobName 校验路径里的任务名（只允许小写字母、数字与下划线）。
func jobName(r *http.Request) (string, error) {
	name := chi.URLParam(r, "name")
	if name == "" || len(name) > 64 {
		return "", model.NotFound("任务不存在")
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return "", model.NotFound("任务不存在")
		}
	}
	return name, nil
}

// 任务间隔的允许范围（秒）。
const (
	minJobInterval = 5
	maxJobInterval = 30 * 24 * 3600
)

// destructiveJobs 是会删除数据的任务：手动触发它们仅超级管理员可用，并且要二次验证。
// （保留天数本身有下限，见 sysconf 的数据清理分组；这里防的是「调低保留期后立刻手动跑一次清理」。）
var destructiveJobs = map[string]bool{"cleanup": true, "messaging_clean": true}

// destructiveJobGuard 给 POST /jobs/{name}/run 用：清理类任务走「超管 + 二次验证」，其它任务原样放行。
func (h *handler) destructiveJobGuard(next http.Handler) http.Handler {
	guarded := h.reauth(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !destructiveJobs[chi.URLParam(r, "name")] {
			next.ServeHTTP(w, r)
			return
		}
		if !me(r).IsSuper {
			httpx.Fail(w, r, model.Forbidden("清理类任务只有超级管理员可以手动运行"))
			return
		}
		guarded.ServeHTTP(w, r)
	})
}

// PUT /jobs/{name} {enabled?, interval_seconds?} 仅超级管理员，需二次验证。
func (h *handler) jobUpdate(w http.ResponseWriter, r *http.Request) {
	name, err := jobName(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Enabled         *bool `json:"enabled"`
		IntervalSeconds *int  `json:"interval_seconds"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Enabled == nil && in.IntervalSeconds == nil {
		httpx.Fail(w, r, model.BadRequest("没有要修改的内容"))
		return
	}
	if in.IntervalSeconds != nil && (*in.IntervalSeconds < minJobInterval || *in.IntervalSeconds > maxJobInterval) {
		httpx.Fail(w, r, model.BadRequest("运行间隔应在 %d 秒到 30 天之间", minJobInterval))
		return
	}
	if _, err := store.JobGet(r.Context(), h.a.Pool, name); err != nil {
		httpx.Fail(w, r, notFound(err, "任务不存在"))
		return
	}
	detail := map[string]any{}
	if in.Enabled != nil {
		if _, err := store.JobSetEnabled(r.Context(), h.a.Pool, name, *in.Enabled); err != nil {
			httpx.Fail(w, r, err)
			return
		}
		detail["enabled"] = *in.Enabled
	}
	if in.IntervalSeconds != nil {
		if _, err := store.JobSetInterval(r.Context(), h.a.Pool, name, *in.IntervalSeconds); err != nil {
			httpx.Fail(w, r, err)
			return
		}
		detail["interval_seconds"] = *in.IntervalSeconds
	}
	j, err := store.JobGet(r.Context(), h.a.Pool, name)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "任务不存在"))
		return
	}
	h.audit(r, actJobUpdate, name, detail)
	httpx.OK(w, toJobItem(j))
}

// POST /jobs/{name}/run 立即运行一次：把下次运行时间置为现在并唤醒调度器（由 worker 进程执行，接口不等待结果）。
func (h *handler) jobRun(w http.ResponseWriter, r *http.Request) {
	name, err := jobName(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	hit, err := store.JobTrigger(r.Context(), h.a.Pool, name)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !hit {
		httpx.Fail(w, r, model.NotFound("任务不存在"))
		return
	}
	if err := h.a.Cache.Publish(r.Context(), cache.ChanJobWake, name); err != nil {
		// 唤醒失败不影响结果：调度器下一轮轮询也会执行
		h.a.Logger.WarnContext(r.Context(), "admin: 唤醒任务调度器失败", "job", name, "err", err)
	}
	j, err := store.JobGet(r.Context(), h.a.Pool, name)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "任务不存在"))
		return
	}
	h.audit(r, actJobRun, name, nil)
	httpx.OK(w, toJobItem(j))
}

// ---------------------------------------------------------------- 系统信息

// appVersion 返回展示用版本号。
func appVersion() string {
	if Version != "" {
		return Version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

// GET /system/info 版本、迁移状态、PG / Redis 健康、已注册插件。
func (h *handler) systemInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := h.a.Now()

	type migItem struct {
		Version   string     `json:"version"`
		Applied   bool       `json:"applied"`
		AppliedAt *time.Time `json:"applied_at"`
	}
	migs := []migItem{}
	pending := 0
	migErr := ""
	if list, err := db.MigrationStatus(ctx, h.a.Pool); err != nil {
		h.a.Logger.ErrorContext(ctx, "admin: 读取迁移状态失败", "err", err)
		migErr = "读取迁移状态失败"
	} else {
		for _, m := range list {
			migs = append(migs, migItem{Version: m.Version, Applied: m.AppliedAt != nil, AppliedAt: m.AppliedAt})
			if m.AppliedAt == nil {
				pending++
			}
		}
	}

	type health struct {
		OK        bool   `json:"ok"`
		LatencyMs int64  `json:"latency_ms"`
		Error     string `json:"error,omitempty"`
	}
	probe := func(name string, fn func() error) health {
		t := time.Now()
		err := fn()
		hl := health{OK: err == nil, LatencyMs: time.Since(t).Milliseconds()}
		if err != nil {
			// 连接错误可能带地址等内部信息：只进日志，不回给前端
			h.a.Logger.ErrorContext(ctx, "admin: 健康检查失败", "target", name, "err", err)
			hl.Error = "连接失败"
		}
		return hl
	}
	pg := probe("postgres", func() error { return h.a.Pool.Ping(ctx) })
	rd := probe("redis", func() error { return h.a.Cache.Ping(ctx) })

	plugins := make([]pluginItem, 0, 8)
	for _, info := range channel.All() {
		if it, ok := pluginInfo(info.Name); ok {
			plugins = append(plugins, it)
		}
	}

	jobs, err := store.JobList(ctx, h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	jobFailed := 0
	for _, j := range jobs {
		if j.Enabled && j.LastStatus == model.JobFailed {
			jobFailed++
		}
	}

	httpx.OK(w, map[string]any{
		"version":        appVersion(),
		"go_version":     runtime.Version(),
		"os_arch":        runtime.GOOS + "/" + runtime.GOARCH,
		"started_at":     startedAt,
		"uptime_seconds": int64(time.Since(startedAt).Seconds()),
		"server_time":    now,
		"timezone":       model.Location.String(),
		"site_url":       h.a.SiteURL(ctx),
		"healthy":        pg.OK && rd.OK,
		"postgres":       pg,
		"redis":          rd,
		"migrations": map[string]any{
			"items":   migs,
			"pending": pending,
			"error":   migErr,
		},
		"plugins":     plugins,
		"jobs_total":  len(jobs),
		"jobs_failed": jobFailed,
		"goroutines":  runtime.NumGoroutine(),
	})
}
