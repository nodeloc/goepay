package notice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 接收地址、订阅、测试发送、投递记录。merchantID = 0 表示平台级（后台管理员配置）。

// ReceiverInput 是新增 / 修改接收地址的入参。修改时 email、url、key、secret、token 留空表示沿用原值（这些字段只以遮挡摘要展示）。
type ReceiverInput struct {
	Kind   string `json:"kind"` // 修改时忽略（渠道不可改）
	Name   string `json:"name"`
	Status *int16 `json:"status"` // 0 停用 1 启用；新增时默认 1
	ReceiverConfig
}

// ReceiverView 是对外展示的接收地址（不含密钥，只有遮挡摘要）。
type ReceiverView struct {
	ID        int64      `json:"id"`
	Kind      string     `json:"kind"`
	Name      string     `json:"name"`
	Hint      string     `json:"hint"`
	Status    int16      `json:"status"`
	LastAt    *time.Time `json:"last_at"`
	LastError string     `json:"last_error"`
	CreatedAt time.Time  `json:"created_at"`
	ChatID    string     `json:"chat_id,omitempty"` // telegram：会话 ID 不敏感，原样返回便于修改
}

func toView(r *model.NoticeReceiver, c *ReceiverConfig) ReceiverView {
	v := ReceiverView{ID: r.ID, Kind: r.Kind, Name: r.Name, Hint: r.Hint, Status: r.Status, LastAt: r.LastAt,
		LastError: r.LastError, CreatedAt: r.CreatedAt}
	if c != nil && r.Kind == model.NoticeTelegram {
		v.ChatID = c.ChatID
	}
	return v
}

// MerchantKinds 返回商户可用的渠道（系统设置 notice_merchant_kinds 与已实现渠道的交集）。
func (s *Service) MerchantKinds(ctx context.Context) []KindInfo {
	allowed := map[string]bool{}
	for _, k := range strings.Split(s.d.Conf.GetString(ctx, sysconf.KeyNoticeMerchantKinds), ",") {
		allowed[strings.TrimSpace(k)] = true
	}
	var out []KindInfo
	for _, k := range Kinds {
		if allowed[k.Kind] {
			out = append(out, k)
		}
	}
	return out
}

func (s *Service) kindAllowed(ctx context.Context, merchantID int64, kind string) bool {
	if !validKind(kind) {
		return false
	}
	if merchantID == 0 {
		return true
	}
	for _, k := range s.MerchantKinds(ctx) {
		if k.Kind == kind {
			return true
		}
	}
	return false
}

func (s *Service) openConfig(r *model.NoticeReceiver) (ReceiverConfig, error) {
	var c ReceiverConfig
	if r.Config == "" {
		return c, nil
	}
	if err := s.d.Secret.OpenJSON(r.Config, &c); err != nil {
		return c, fmt.Errorf("notice: 解密接收地址配置失败：%w", err)
	}
	return c, nil
}

// Receivers 返回某主体的全部接收地址。
func (s *Service) Receivers(ctx context.Context, merchantID int64) ([]ReceiverView, error) {
	list, err := store.NoticeReceiversOf(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, err
	}
	out := make([]ReceiverView, 0, len(list))
	for i := range list {
		var cp *ReceiverConfig
		if list[i].Kind == model.NoticeTelegram {
			if c, err := s.openConfig(&list[i]); err == nil {
				cp = &c
			}
		}
		out = append(out, toView(&list[i], cp))
	}
	return out, nil
}

func checkName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", model.BadRequest("请填写名称")
	}
	if utf8.RuneCountInString(name) > 32 {
		return "", model.BadRequest("名称不能超过 32 个字")
	}
	return name, nil
}

// CreateReceiver 新增接收地址。商户受渠道白名单与数量上限约束。
func (s *Service) CreateReceiver(ctx context.Context, merchantID int64, in ReceiverInput) (*ReceiverView, error) {
	kind := strings.TrimSpace(in.Kind)
	if !s.kindAllowed(ctx, merchantID, kind) {
		return nil, model.BadRequest("不支持该通知渠道")
	}
	name, err := checkName(in.Name)
	if err != nil {
		return nil, err
	}
	if merchantID > 0 {
		n, err := store.NoticeReceiverCount(ctx, s.d.Pool, merchantID)
		if err != nil {
			return nil, err
		}
		if limit := s.d.Conf.GetInt(ctx, sysconf.KeyNoticeReceiverLimit); limit > 0 && n >= limit {
			return nil, model.Rejected("接收地址最多 %d 个", limit)
		}
	}
	if merchantID > 0 && kind == model.NoticeEmail && strings.TrimSpace(in.Email) == "" {
		// 商户的邮件接收地址只能是自己的登录邮箱：留空时直接取登录邮箱
		if m, err := store.MerchantGet(ctx, s.d.Pool, merchantID); err == nil && m.Email != nil {
			in.Email = *m.Email
		}
	}
	cfg, err := normalize(kind, in.ReceiverConfig, nil)
	if err != nil {
		return nil, err
	}
	if err := s.checkMerchantEmail(ctx, merchantID, kind, cfg, nil); err != nil {
		return nil, err
	}
	sealed, err := s.d.Secret.SealJSON(cfg)
	if err != nil {
		return nil, err
	}
	status := int16(model.StatusOn)
	if in.Status != nil && *in.Status == model.StatusOff {
		status = model.StatusOff
	}
	r := &model.NoticeReceiver{MerchantID: merchantID, Kind: kind, Name: name, Config: sealed, Hint: hint(kind, cfg), Status: status}
	if err := store.NoticeReceiverInsert(ctx, s.d.Pool, r); err != nil {
		return nil, err
	}
	v := toView(r, &cfg)
	return &v, nil
}

// UpdateReceiver 修改接收地址（名称、启停、配置；渠道不可改）。
func (s *Service) UpdateReceiver(ctx context.Context, merchantID, id int64, in ReceiverInput) (*ReceiverView, error) {
	r, err := store.NoticeReceiverGetOwned(ctx, s.d.Pool, merchantID, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errReceiverNotFound
	}
	if err != nil {
		return nil, err
	}
	old, err := s.openConfig(r)
	if err != nil {
		return nil, err
	}
	name, err := checkName(in.Name)
	if err != nil {
		return nil, err
	}
	cfg, err := normalize(r.Kind, in.ReceiverConfig, &old)
	if err != nil {
		return nil, err
	}
	if err := s.checkMerchantEmail(ctx, merchantID, r.Kind, cfg, &old); err != nil {
		return nil, err
	}
	sealed, err := s.d.Secret.SealJSON(cfg)
	if err != nil {
		return nil, err
	}
	f := store.Fields{"name": name, "config": sealed, "hint": hint(r.Kind, cfg)}
	if in.Status != nil {
		if *in.Status != model.StatusOff && *in.Status != model.StatusOn {
			return nil, model.BadRequest("状态无效")
		}
		f["status"] = *in.Status
	}
	if _, err := store.NoticeReceiverUpdate(ctx, s.d.Pool, merchantID, id, f); err != nil {
		return nil, err
	}
	r, err = store.NoticeReceiverGetOwned(ctx, s.d.Pool, merchantID, id)
	if err != nil {
		return nil, err
	}
	v := toView(r, &cfg)
	return &v, nil
}

// errNoticeEmailNotOwned：商户的邮件接收地址必须是自己的登录邮箱。
var errNoticeEmailNotOwned = model.Rejected("邮件通知只能发往账号的登录邮箱；如需改用其它邮箱，请先在「账号安全」中通过验证码更换登录邮箱")

// checkMerchantEmail 限制商户的邮件接收地址只能是其登录邮箱（绑定 / 更换登录邮箱都要通过发往该邮箱的验证码），
// 防止商户借平台的发信账号向任意地址发送内容部分可控的邮件。地址未变化的修改（如改名、启停）不受影响；
// 平台级接收地址（merchantID = 0，后台管理员配置）不受此限制。
func (s *Service) checkMerchantEmail(ctx context.Context, merchantID int64, kind string, cfg ReceiverConfig, old *ReceiverConfig) error {
	if merchantID <= 0 || kind != model.NoticeEmail {
		return nil
	}
	if old != nil && strings.EqualFold(old.Email, cfg.Email) {
		return nil
	}
	m, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		return err
	}
	if m.Email == nil || !strings.EqualFold(strings.TrimSpace(*m.Email), cfg.Email) {
		return errNoticeEmailNotOwned
	}
	return nil
}

// DeleteReceiver 删除接收地址，并把它从订阅里移除。
func (s *Service) DeleteReceiver(ctx context.Context, merchantID, id int64) error {
	var ok bool
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		var err error
		ok, err = store.NoticeReceiverDelete(ctx, tx, merchantID, id)
		return err
	})
	if err != nil {
		return err
	}
	if !ok {
		return errReceiverNotFound
	}
	s.invalidateSubs(ctx)
	return nil
}

// TestResult 是测试发送的结果。
type TestResult struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// TestReceiver 立即向接收地址发送一条测试消息（同步、不重试），结果写入投递记录（event_id = 0）。
func (s *Service) TestReceiver(ctx context.Context, merchantID, id int64) (*TestResult, error) {
	r, err := store.NoticeReceiverGetOwned(ctx, s.d.Pool, merchantID, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errReceiverNotFound
	}
	if err != nil {
		return nil, err
	}
	if merchantID > 0 && !s.kindAllowed(ctx, merchantID, r.Kind) {
		return nil, model.Rejected("平台已停用该通知渠道")
	}
	cfg, err := s.openConfig(r)
	if err != nil {
		return nil, err
	}
	now := s.now()
	site := s.siteName(ctx)
	name := r.Name
	if markdownKind(r.Kind) {
		// 站点名称与接收地址名称都是可编辑的文字：按 Markdown 发送时转义
		site, name = mdEscapeVar(site), mdEscapeVar(name)
	}
	msg := Message{
		Event: "test", EventTitle: "测试消息", MerchantID: merchantID, At: now,
		Title:   site + " 通知测试",
		Content: "这是一条测试消息，收到说明「" + name + "」配置正确。\n时间：" + now.In(model.Location).Format("2006-01-02 15:04:05"),
		Data:    map[string]string{"test": "1"},
	}
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	sendErr := s.deliver(sctx, r.Kind, cfg, msg)
	d := &model.NoticeDelivery{
		Event: "test", MerchantID: merchantID, ReceiverID: r.ID, Kind: r.Kind, Title: msg.Title, Content: msg.Content,
		Status: model.NoticeDelivered, Attempts: 1, NextAt: now, LastAt: &now,
	}
	res := &TestResult{OK: sendErr == nil}
	if sendErr != nil {
		res.Error = errText(sendErr)
		d.Status, d.LastError = model.NoticeAbandoned, res.Error
	}
	wctx := context.WithoutCancel(ctx)
	if _, err := store.NoticeDeliveryInsert(wctx, s.d.Pool, d); err != nil {
		s.d.Logger.WarnContext(ctx, "notice: 写入测试发送记录失败", "err", err)
	}
	if err := store.NoticeReceiverTouch(wctx, s.d.Pool, r.ID, now, res.Error); err != nil {
		s.d.Logger.WarnContext(ctx, "notice: 记录接收地址投递结果失败", "err", err)
	}
	return res, nil
}

// ---------------------------------------------------------------- 订阅

// SubscriptionView 是某个事件的订阅状态（未订阅的事件也会列出，enabled=false）。
type SubscriptionView struct {
	Event       string            `json:"event"`
	Title       string            `json:"title"`
	Note        string            `json:"note,omitempty"`
	Enabled     bool              `json:"enabled"`
	ReceiverIDs []int64           `json:"receiver_ids"`
	Params      map[string]string `json:"params"`
	ParamDefs   []ParamDef        `json:"param_defs"`
	UpdatedAt   *time.Time        `json:"updated_at"`
}

// Subscriptions 返回某主体可订阅的全部事件及其订阅状态。
func (s *Service) Subscriptions(ctx context.Context, merchantID int64) ([]SubscriptionView, error) {
	list, err := store.NoticeSubscriptionsOf(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, err
	}
	byEvent := map[string]*model.NoticeSubscription{}
	for i := range list {
		byEvent[list[i].Event] = &list[i]
	}
	var out []SubscriptionView
	for _, e := range Events(scopeOf(merchantID)) {
		v := SubscriptionView{Event: e.Key, Title: e.Title, Note: e.Note, ReceiverIDs: []int64{}, Params: defaultParams(&e), ParamDefs: e.Params}
		if sub, ok := byEvent[e.Key]; ok {
			at := sub.UpdatedAt
			v.Enabled, v.UpdatedAt = sub.Enabled, &at
			if sub.ReceiverIDs != nil {
				v.ReceiverIDs = sub.ReceiverIDs
			}
			for k, val := range parseParams(sub.Params) {
				v.Params[k] = val
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func defaultParams(e *EventDef) map[string]string {
	m := map[string]string{}
	for _, p := range e.Params {
		m[p.Key] = p.Default
	}
	return m
}

func parseParams(raw json.RawMessage) map[string]string {
	m := map[string]string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

// SubscriptionInput 是保存订阅的入参。
type SubscriptionInput struct {
	Enabled     bool              `json:"enabled"`
	ReceiverIDs []int64           `json:"receiver_ids"`
	Params      map[string]string `json:"params"`
}

// SaveSubscription 保存某主体对某事件的订阅。接收地址必须属于该主体；参数按事件定义校验。
func (s *Service) SaveSubscription(ctx context.Context, merchantID int64, event string, in SubscriptionInput) (*SubscriptionView, error) {
	def := Event(event)
	if def == nil || def.Scope != scopeOf(merchantID) {
		return nil, errEventUnknown
	}
	ids := slices.Clone(in.ReceiverIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > 20 {
		return nil, model.BadRequest("接收地址过多")
	}
	if len(ids) > 0 {
		owned, err := store.NoticeReceiversOf(ctx, s.d.Pool, merchantID)
		if err != nil {
			return nil, err
		}
		have := map[int64]bool{}
		for _, r := range owned {
			have[r.ID] = true
		}
		for _, id := range ids {
			if !have[id] {
				return nil, model.BadRequest("接收地址 %d 不存在", id)
			}
		}
	}
	if in.Enabled && len(ids) == 0 {
		return nil, model.BadRequest("请至少选择一个接收地址")
	}
	params, err := checkParams(def, in.Params, in.Enabled)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(params)
	sub := &model.NoticeSubscription{MerchantID: merchantID, Event: event, ReceiverIDs: ids, Params: raw, Enabled: in.Enabled}
	if err := store.NoticeSubscriptionUpsert(ctx, s.d.Pool, sub); err != nil {
		return nil, err
	}
	s.invalidateSubs(ctx)
	at := sub.UpdatedAt
	v := SubscriptionView{Event: event, Title: def.Title, Note: def.Note, Enabled: sub.Enabled, ReceiverIDs: ids,
		Params: defaultParams(def), ParamDefs: def.Params, UpdatedAt: &at}
	if v.ParamDefs == nil {
		v.ParamDefs = []ParamDef{}
	}
	for k, val := range params {
		v.Params[k] = val
	}
	return &v, nil
}

// checkParams 校验并规范化订阅参数；未定义的参数被丢弃。
func checkParams(def *EventDef, in map[string]string, enabled bool) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range def.Params {
		v := strings.TrimSpace(in[p.Key])
		if v == "" {
			v = p.Default
		}
		switch p.Type {
		case ParamAmount:
			if v == "" {
				if p.Required && enabled {
					return nil, model.BadRequest("请填写「%s」", p.Title)
				}
				continue
			}
			a, err := money.Parse(v)
			if err != nil || a < 0 {
				return nil, model.BadRequest("「%s」金额格式不正确", p.Title)
			}
			if p.Required && enabled && a <= 0 {
				return nil, model.BadRequest("「%s」必须大于 0", p.Title)
			}
			v = a.String()
		case ParamInt:
			n, err := strconv.Atoi(v)
			if err != nil || n < 5 || n > 500 {
				return nil, model.BadRequest("「%s」取值 5～500", p.Title)
			}
			v = strconv.Itoa(n)
		case ParamBool:
			if v == "true" || v == "1" {
				v = "1"
			} else {
				v = "0"
			}
		}
		out[p.Key] = v
	}
	return out, nil
}

func paramAmount(params map[string]string, key string) money.Amount {
	a, err := money.Parse(params[key])
	if err != nil {
		return 0
	}
	return a
}

// ---------------------------------------------------------------- 投递记录

// DeliveryFilter 是投递记录的过滤条件。
type DeliveryFilter = store.NoticeDeliveryFilter

// Deliveries 分页查询投递记录。
func (s *Service) Deliveries(ctx context.Context, f DeliveryFilter, p store.Page) ([]model.NoticeDelivery, int64, error) {
	return store.NoticeDeliveryList(ctx, s.d.Pool, f, p)
}

// Resend 把一条已结束的投递重新置为待投递（merchantID 非 nil 时要求属于该主体）。测试发送的记录不可重发。
func (s *Service) Resend(ctx context.Context, id int64, merchantID *int64) error {
	ok, err := store.NoticeDeliveryReset(ctx, s.d.Pool, id, merchantID, s.now())
	if err != nil {
		return err
	}
	if !ok {
		return model.NotFound("投递记录不存在、仍在投递中或不可重发")
	}
	return nil
}

func (s *Service) siteName(ctx context.Context) string {
	if v := s.d.Conf.GetString(ctx, sysconf.KeySiteName); v != "" {
		return v
	}
	return "GoePay"
}

func idStr(id int64) string { return strconv.FormatInt(id, 10) }
