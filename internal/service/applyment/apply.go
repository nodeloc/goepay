package applyment

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	ap "github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/subchannel"
	"github.com/nodeloc/goepay/internal/store"
)

// 表单数据（info）里的系统保留键：以 "_" 开头，前端提交的同名键一律丢弃，也从不输出。
const (
	keySecrets   = "_secrets"   // 上游下发的凭据（如授权令牌）
	keySubConfig = "_subconfig" // 进件完成后创建子通道用的覆盖参数
)

// ---------------------------------------------------------------- 读取与解密

// Get 读取进件申请。merchantID 非 0 时必须属于该商户，否则按不存在处理。
func (s *Service) Get(ctx context.Context, id, merchantID int64) (*model.ApplyMerchant, error) {
	a, err := store.ApplyMerchantGet(ctx, s.d.Pool, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("进件申请不存在")
		}
		return nil, err
	}
	if merchantID != 0 && a.MerchantID != merchantID {
		return nil, model.NotFound("进件申请不存在")
	}
	return a, nil
}

// openInfo 解密表单数据。
func (s *Service) openInfo(a *model.ApplyMerchant) (map[string]any, error) {
	info := map[string]any{}
	if a.Info == "" {
		return info, nil
	}
	if err := s.d.Secret.OpenJSON(a.Info, &info); err != nil {
		s.d.Logger.Error("applyment: 进件资料解密失败", "apply_id", a.ID)
		return nil, model.Internal("进件资料无法读取（主密钥可能已更换）")
	}
	return info, nil
}

func (s *Service) sealInfo(info map[string]any) (string, error) {
	raw, err := json.Marshal(info)
	if err != nil {
		return "", err
	}
	if len(raw) > maxInfoBytes {
		return "", model.BadRequest("进件资料过多")
	}
	return s.d.Secret.Seal(string(raw))
}

func extOf(a *model.ApplyMerchant) map[string]any {
	ext := map[string]any{}
	if len(a.Ext) > 0 {
		_ = json.Unmarshal(a.Ext, &ext)
	}
	return ext
}

func strMap(v any) map[string]string {
	out := map[string]string{}
	if m, ok := v.(map[string]any); ok {
		for k, x := range m {
			if s, ok := x.(string); ok {
				out[k] = s
			}
		}
	}
	return out
}

// application 组装插件可见的申请。
func (s *Service) application(a *model.ApplyMerchant, info map[string]any) *ap.Application {
	pub := map[string]any{}
	for k, v := range info {
		if !strings.HasPrefix(k, "_") {
			pub[k] = v
		}
	}
	return &ap.Application{
		MerchantID: a.MerchantID, ApplyNo: a.ApplyNo, ThirdID: a.ThirdID, MchType: a.MchType, MchName: a.MchName,
		SubMchID: a.SubMchID, Status: a.Status, Info: pub, Secrets: strMap(info[keySecrets]), Ext: extOf(a),
	}
}

// loaded 是一次操作所需的全部上下文。
type loaded struct {
	row    *model.ApplyMerchant
	ac     *model.ApplyChannel
	plugin ap.Plugin
	env    *ap.Env
	info   map[string]any
}

func (s *Service) load(ctx context.Context, a *model.ApplyMerchant) (*loaded, error) {
	ac, err := s.GetChannel(ctx, a.ApplyChannelID)
	if err != nil {
		return nil, err
	}
	p, err := pluginOf(ac.Plugin)
	if err != nil {
		return nil, err
	}
	env, err := s.env(ctx, ac)
	if err != nil {
		return nil, err
	}
	info, err := s.openInfo(a)
	if err != nil {
		return nil, err
	}
	return &loaded{row: a, ac: ac, plugin: p, env: env, info: info}, nil
}

// ---------------------------------------------------------------- 表单

// FormView 是取表单接口的结果。
type FormView struct {
	Channel  *model.ApplyChannel `json:"apply_channel"`
	MchTypes []channel.Option    `json:"mch_types"`
	MchType  string              `json:"mch_type"`
	Form     *ap.Form            `json:"form"`
	Info     map[string]any      `json:"info"`
	Price    string              `json:"price"`
	Paid     bool                `json:"paid"`
}

// Form 返回某渠道、某主体类型的进件表单。existing 非 nil 时为编辑：info 为脱敏后的已填值。
func (s *Service) Form(ctx context.Context, ac *model.ApplyChannel, mchType string, existing *model.ApplyMerchant) (*FormView, error) {
	p, err := pluginOf(ac.Plugin)
	if err != nil {
		return nil, err
	}
	info := p.Info()
	if mchType == "" {
		if existing != nil {
			mchType = existing.MchType
		} else if len(info.MchTypes) > 0 {
			mchType = info.MchTypes[0].Value
		}
	}
	if !info.HasMchType(mchType) {
		return nil, model.BadRequest("不支持的主体类型")
	}
	env, err := s.env(ctx, ac)
	if err != nil {
		return nil, err
	}
	form, err := p.Form(ctx, env, mchType)
	if err != nil {
		return nil, upstreamErr(err)
	}
	v := &FormView{Channel: ac, MchTypes: info.MchTypes, MchType: mchType, Form: form, Price: ac.Price.String()}
	if existing != nil {
		data, err := s.openInfo(existing)
		if err != nil {
			return nil, err
		}
		v.Info, v.Paid = form.Mask(data), existing.Paid
	} else {
		v.Info = form.Defaults()
	}
	return v, nil
}

// fieldErr 把表单校验错误转成业务错误。
func fieldErr(err error) error {
	var fe *ap.FieldError
	if errors.As(err, &fe) {
		return &FieldError{BizError: model.BadRequest("%s", fe.Msg), Field: fe.Field}
	}
	return err
}

// FieldError 是带字段 key 的参数错误（前端可据此定位到字段）。
type FieldError struct {
	*model.BizError
	Field string
}

func (e *FieldError) Unwrap() error { return e.BizError }

// prepareInfo 规整、还原掩码并校验提交的表单数据。old 为已保存的数据（新建时为空）。
func prepareInfo(form *ap.Form, old, in map[string]any, full bool) (map[string]any, error) {
	if in == nil {
		in = map[string]any{}
	}
	form.Restore(old, in)
	clean := form.Clean(in)
	if err := form.Validate(clean, full); err != nil {
		return nil, fieldErr(err)
	}
	// 系统保留键沿用旧值
	for k, v := range old {
		if strings.HasPrefix(k, "_") {
			clean[k] = v
		}
	}
	return clean, nil
}

// checkFiles 确认表单引用的材料都是该商户在该进件渠道下上传的。
func (s *Service) checkFiles(ctx context.Context, form *ap.Form, info map[string]any, merchantID, applyChannelID int64) error {
	seen := map[int64]bool{}
	var ids []int64
	for _, v := range form.FileIDs(info) {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return model.BadRequest("材料文件不正确，请重新上传")
		}
		if !seen[n] {
			seen[n] = true
			ids = append(ids, n)
		}
	}
	n, err := store.ApplyFilesOwnedCount(ctx, s.d.Pool, ids, merchantID, applyChannelID)
	if err != nil {
		return err
	}
	if n != len(ids) {
		return model.BadRequest("部分材料文件不存在或已失效，请重新上传")
	}
	return nil
}

// mchNameOf 从表单里推断展示用的商户名称。
func mchNameOf(info map[string]any) string {
	for _, k := range []string{"merchant_name", "mch_name", "merchant_shortname", "biz_store_name"} {
		if v := ap.Str(info, k); v != "" {
			if utf8.RuneCountInString(v) > 100 {
				v = string([]rune(v)[:100])
			}
			return v
		}
	}
	return ""
}

// ---------------------------------------------------------------- 新建 / 修改

// SaveInput 是新建 / 修改进件申请的入参。
type SaveInput struct {
	ApplyChannelID int64 // 仅新建
	MerchantID     int64 // 仅新建
	MchType        string
	Info           map[string]any
	Submit         bool // 保存后立即提交
}

// Create 新建进件申请（草稿）。m 为 nil 表示管理员代商户填写；否则为商户本人。
// in.Submit 为 true 时保存后立即提交：提交失败时申请仍保留为草稿，返回的申请非空且同时返回错误。
func (s *Service) Create(ctx context.Context, in SaveInput, m *model.Merchant) (*model.ApplyMerchant, error) {
	merchantID := in.MerchantID
	if m != nil {
		merchantID = m.ID
	}
	if _, err := store.MerchantGet(ctx, s.d.Pool, merchantID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.BadRequest("商户不存在")
		}
		return nil, err
	}
	ac, err := s.ChannelFor(ctx, in.ApplyChannelID, m)
	if err != nil {
		return nil, err
	}
	fv, err := s.Form(ctx, ac, in.MchType, nil)
	if err != nil {
		return nil, err
	}
	info, err := prepareInfo(fv.Form, map[string]any{}, in.Info, false)
	if err != nil {
		return nil, err
	}
	if err := s.checkFiles(ctx, fv.Form, info, merchantID, ac.ID); err != nil {
		return nil, err
	}
	sealed, err := s.sealInfo(info)
	if err != nil {
		return nil, err
	}
	row := &model.ApplyMerchant{ApplyChannelID: ac.ID, MerchantID: merchantID, MchType: fv.MchType,
		MchName: mchNameOf(info), Status: model.ApplyDraft, Info: sealed, Ext: json.RawMessage(`{}`)}
	for i := 0; ; i++ {
		row.ApplyNo = "AP" + s.d.IDGen.BizNo(ctx)
		err = store.ApplyMerchantInsert(ctx, s.d.Pool, row)
		if err == nil || !db.IsUniqueViolation(err) || i >= 2 {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	if in.Submit {
		sub, err := s.Submit(ctx, row.ID, merchantID)
		if err != nil && sub == nil {
			sub = row
		}
		return sub, err
	}
	return row, nil
}

// editable 判断申请当前能否修改资料。
func editable(a *model.ApplyMerchant) error {
	if a.Submitting {
		return model.Rejected("提交结果正在确认中，请稍后查询进度")
	}
	if a.Status != model.ApplyDraft && a.Status != model.ApplyRejected {
		return model.Rejected("只有草稿或被驳回的申请可以修改")
	}
	return nil
}

// Update 修改草稿或被驳回的申请。merchantID 非 0 时校验归属。in.Submit 的语义同 Create。
func (s *Service) Update(ctx context.Context, id, merchantID int64, in SaveInput, m *model.Merchant) (*model.ApplyMerchant, error) {
	a, err := s.Get(ctx, id, merchantID)
	if err != nil {
		return nil, err
	}
	if err := editable(a); err != nil {
		return nil, err
	}
	ac, err := s.ChannelFor(ctx, a.ApplyChannelID, m)
	if err != nil {
		return nil, err
	}
	mchType := in.MchType
	if mchType == "" {
		mchType = a.MchType
	}
	if mchType != a.MchType && a.ThirdID != "" {
		return nil, model.Rejected("已提交过的申请不能更换主体类型")
	}
	fv, err := s.Form(ctx, ac, mchType, nil)
	if err != nil {
		return nil, err
	}
	old, err := s.openInfo(a)
	if err != nil {
		return nil, err
	}
	info, err := prepareInfo(fv.Form, old, in.Info, false)
	if err != nil {
		return nil, err
	}
	if err := s.checkFiles(ctx, fv.Form, info, a.MerchantID, a.ApplyChannelID); err != nil {
		return nil, err
	}
	sealed, err := s.sealInfo(info)
	if err != nil {
		return nil, err
	}
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		cur, err := store.ApplyMerchantGetForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := editable(cur); err != nil {
			return err
		}
		_, err = store.ApplyMerchantUpdate(ctx, tx, id, store.Fields{"info": sealed, "mch_type": fv.MchType, "mch_name": mchNameOf(info)})
		return err
	})
	if err != nil {
		return nil, err
	}
	if in.Submit {
		sub, err := s.Submit(ctx, id, merchantID)
		if err != nil && sub == nil {
			sub, _ = s.Get(ctx, id, 0)
		}
		return sub, err
	}
	return s.Get(ctx, id, 0)
}

// ---------------------------------------------------------------- 提交

// filesOf 实现 ap.Files：只能读到本申请所属商户在同一进件渠道下上传的材料。
type filesOf struct {
	s   *Service
	row *model.ApplyMerchant
}

func (f filesOf) Get(ctx context.Context, id string) (*ap.File, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return nil, model.NotFound("文件不存在")
	}
	af, data, err := f.s.File(ctx, n, f.row.MerchantID)
	if err != nil {
		return nil, err
	}
	if af.ApplyChannelID != f.row.ApplyChannelID {
		return nil, model.NotFound("文件不存在")
	}
	return &ap.File{ID: id, Name: af.Name, Mime: af.Mime, Data: data, UpstreamID: af.UpstreamID}, nil
}

func (f filesOf) SetUpstream(ctx context.Context, id, upstreamID string) error {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	return store.ApplyFileSetUpstream(ctx, f.s.d.Pool, n, upstreamID)
}

// Submit 提交进件申请（草稿或已驳回）。merchantID 非 0 时校验归属，并要求渠道对该商户可用。
//
// 返回约定：上游明确不受理时返回申请（已回到提交前状态）与可展示的业务错误；结果未知时返回申请（submitting=true）、错误为 nil。
func (s *Service) Submit(ctx context.Context, id, merchantID int64) (*model.ApplyMerchant, error) {
	a, err := s.Get(ctx, id, merchantID)
	if err != nil {
		return nil, err
	}
	if err := editable(a); err != nil {
		return a, err
	}
	if merchantID != 0 {
		m, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
		if err != nil {
			return nil, err
		}
		if _, err := s.ChannelFor(ctx, a.ApplyChannelID, m); err != nil {
			return a, err
		}
	}
	l, err := s.load(ctx, a)
	if err != nil {
		return a, err
	}
	if err := s.requireDirect(ctx, l.ac.ChannelID); err != nil {
		return a, err
	}
	form, err := l.plugin.Form(ctx, l.env, a.MchType)
	if err != nil {
		return a, upstreamErr(err)
	}
	pub := form.Clean(l.info)
	if err := form.Validate(pub, true); err != nil {
		return a, fieldErr(err)
	}

	// 第一步：事务内锁定申请，标记「提交中」，首次提交时扣进件费
	var (
		prevStatus int16
		charged    bool
	)
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		cur, err := store.ApplyMerchantGetForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := editable(cur); err != nil {
			return err
		}
		if cur.Info != a.Info {
			return model.Conflict("进件资料刚刚被修改，请刷新后重试")
		}
		prevStatus = cur.Status
		f := store.Fields{"status": int16(model.ApplyAuditing), "submitting": true, "reason": ""}
		if !cur.Paid && l.ac.Price > 0 {
			if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
				MerchantID: cur.MerchantID, Direction: model.DirExpense, Amount: l.ac.Price,
				BizType: model.BalApplyFee, TradeNo: cur.ApplyNo, Remark: "进件费：" + l.ac.Name,
			}); err != nil {
				if errors.Is(err, model.ErrInsufficientBalance) {
					return &model.BizError{Code: model.ErrInsufficientBalance.Code, HTTPStatus: model.ErrInsufficientBalance.HTTPStatus,
						Msg: "余额不足，进件费 " + l.ac.Price.String() + " 元，请先充值"}
				}
				return err
			}
			f["paid"], f["fee"] = true, l.ac.Price
			charged = true
		}
		_, err = store.ApplyMerchantUpdate(ctx, tx, id, f)
		return err
	})
	if err != nil {
		return a, err
	}

	// 第二步：调用上游
	res, callErr := l.plugin.Submit(ctx, &ap.SubmitRequest{Env: l.env, App: s.application(a, l.info), Files: filesOf{s: s, row: a}})

	// 第三步：按三态收敛
	var ce *channel.Error
	switch {
	case callErr == nil && res != nil:
		if res.Status == 0 {
			res.Status = model.ApplyAuditing
		}
		row, err := s.apply(ctx, id, res, true)
		if err != nil {
			return nil, err
		}
		return row, nil
	case errors.As(callErr, &ce):
		err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
			cur, err := store.ApplyMerchantGetForUpdate(ctx, tx, id)
			if err != nil {
				return err
			}
			if !cur.Submitting {
				return nil // 已被刷新任务收敛（理论上不会发生）
			}
			f := store.Fields{"status": prevStatus, "submitting": false, "reason": truncate(ce.Error(), 500)}
			if charged && cur.Paid {
				if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
					MerchantID: cur.MerchantID, Direction: model.DirIncome, Amount: cur.Fee,
					BizType: model.BalApplyFeeReturn, TradeNo: cur.ApplyNo, Remark: "进件未被受理，退回进件费",
				}); err != nil {
					return err
				}
				f["paid"], f["fee"] = false, int64(0)
			}
			_, err = store.ApplyMerchantUpdate(ctx, tx, id, f)
			return err
		})
		if err != nil {
			return nil, err
		}
		row, err := s.Get(ctx, id, 0)
		if err != nil {
			return nil, err
		}
		return row, model.Rejected("%s", ce.Error())
	default:
		if callErr == nil {
			callErr = errors.New("插件没有返回结果")
		}
		// 结果未知：保持「审核中 + 提交中」，由刷新任务查询收敛；绝不回退状态，避免重复提交
		s.d.Logger.WarnContext(ctx, "applyment: 提交结果未知，等待查询收敛", "apply_id", id, "apply_no", a.ApplyNo, "err", callErr.Error())
		_, _ = store.ApplyMerchantUpdate(ctx, s.d.Pool, id, store.Fields{"reason": "提交结果确认中，系统会自动查询"})
		return s.Get(ctx, id, 0)
	}
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// ---------------------------------------------------------------- 结果收敛

// queryable 判断当前状态能否向上游查询进度。
func queryable(a *model.ApplyMerchant) bool {
	if a.Submitting {
		return true
	}
	switch a.Status {
	case model.ApplyAuditing, model.ApplyToConfirm, model.ApplyToSign, model.ApplyFinished, model.ApplyRejected:
		return true
	}
	return false
}

// apply 在事务内把上游结果写回申请；fromSubmit 表示来自本次提交（只在仍处于提交中时生效）。
// 状态变为已完成时随后确保子通道已创建。
func (s *Service) apply(ctx context.Context, id int64, res *ap.Result, fromSubmit bool) (*model.ApplyMerchant, error) {
	return s.applyGuarded(ctx, id, res, fromSubmit, nil)
}

// applyGuarded 与 apply 相同，锁住申请之后先执行 guard（可为 nil）：返回错误时什么都不写入。
func (s *Service) applyGuarded(ctx context.Context, id int64, res *ap.Result, fromSubmit bool,
	guard func(tx pgx.Tx, cur *model.ApplyMerchant) error) (*model.ApplyMerchant, error) {
	var finished, subCfgChanged bool
	var prev int16
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		cur, err := store.ApplyMerchantGetForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		prev = cur.Status
		if guard != nil {
			if err := guard(tx, cur); err != nil {
				return err
			}
		}
		if fromSubmit && !cur.Submitting {
			return nil
		}
		f := store.Fields{}
		if res.NotFound {
			if !cur.Submitting {
				return model.Rejected("上游没有找到这张申请单")
			}
			// 提交结果未知后查询不到：上游没有收到，回到草稿，允许重新提交（已扣的进件费保留，重提不再收费）
			f["status"], f["submitting"], f["reason"] = int16(model.ApplyDraft), false, "上游未收到提交，请重新提交"
			_, err = store.ApplyMerchantUpdate(ctx, tx, id, f)
			return err
		}
		to := res.Status
		if to != 0 && !model.ValidApplyStatus(to) {
			return errors.New("applyment: 插件返回了非法状态")
		}
		if cur.Status == model.ApplyFinished && to != 0 && to != model.ApplyFinished && to != model.ApplyCanceled && to != model.ApplyFrozen {
			to = 0 // 已完成的申请不因上游的中间状态回退
		}
		if cur.Status == model.ApplyFrozen && to == model.ApplyFinished && !fromSubmit {
			to = 0 // 被冻结的申请只能由后台解冻
		}
		if to != 0 {
			f["status"] = to
			switch to {
			case model.ApplyRejected, model.ApplyCanceled, model.ApplyFrozen:
				f["reason"] = truncate(res.Reason, 1000)
			default:
				f["reason"] = ""
			}
			finished = to == model.ApplyFinished
		}
		if cur.Submitting {
			f["submitting"] = false
			if to == 0 {
				f["status"] = int16(model.ApplyAuditing)
				f["reason"] = ""
			}
		}
		if res.ThirdID != "" && res.ThirdID != cur.ThirdID {
			f["third_id"] = truncate(res.ThirdID, 150)
		}
		if res.SubMchID != "" && res.SubMchID != cur.SubMchID {
			f["sub_mchid"] = truncate(res.SubMchID, 128)
		}
		if len(res.Ext) > 0 || res.SignURL != "" {
			ext := extOf(cur)
			maps.Copy(ext, res.Ext)
			if res.SignURL != "" {
				ext["sign_url"] = res.SignURL
			}
			raw, err := json.Marshal(ext)
			if err != nil {
				return err
			}
			f["ext"] = string(raw)
		}
		if len(res.Secrets) > 0 || len(res.SubConfig) > 0 {
			info, err := s.openInfo(cur)
			if err != nil {
				return err
			}
			if len(res.Secrets) > 0 {
				sec := strMap(info[keySecrets])
				maps.Copy(sec, res.Secrets)
				info[keySecrets] = sec
			}
			if len(res.SubConfig) > 0 {
				subCfgChanged = !maps.Equal(strMap(info[keySubConfig]), res.SubConfig)
				info[keySubConfig] = res.SubConfig
			}
			sealed, err := s.sealInfo(info)
			if err != nil {
				return err
			}
			f["info"] = sealed
		}
		if len(f) == 0 {
			return nil
		}
		_, err = store.ApplyMerchantUpdate(ctx, tx, id, f)
		return err
	})
	if err != nil {
		return nil, err
	}
	row, err := s.Get(ctx, id, 0)
	if err != nil {
		return nil, err
	}
	if row.Status == model.ApplyFinished && row.SubChannelID != nil && s.d.SubChannel != nil {
		// 已有子通道（例如重新授权）：同步新的子商户参数；从其它状态回到已完成时重新启用
		if subCfgChanged {
			if _, _, err := s.d.SubChannel.Update(ctx, *row.SubChannelID, subchannel.Input{Config: res.SubConfig}, 0); err != nil {
				s.d.Logger.ErrorContext(ctx, "applyment: 同步子通道参数失败", "apply_id", row.ID, "err", err.Error())
			}
		}
		if finished && prev != model.ApplyFinished {
			if err := s.enableSub(ctx, *row.SubChannelID); err != nil {
				s.d.Logger.WarnContext(ctx, "applyment: 启用子通道失败", "apply_id", row.ID, "err", err.Error())
			}
		}
		return row, nil
	}
	if finished || row.Status == model.ApplyFinished {
		return s.ensureSubChannel(ctx, row)
	}
	if row.Status == model.ApplyFrozen || row.Status == model.ApplyCanceled {
		s.disableSub(ctx, row)
	}
	return row, nil
}

// Query 向上游查询进度并更新状态。
func (s *Service) Query(ctx context.Context, id, merchantID int64) (*model.ApplyMerchant, error) {
	a, err := s.Get(ctx, id, merchantID)
	if err != nil {
		return nil, err
	}
	return s.query(ctx, a)
}

func (s *Service) query(ctx context.Context, a *model.ApplyMerchant) (*model.ApplyMerchant, error) {
	if !queryable(a) {
		return a, model.Rejected("当前状态无需查询")
	}
	l, err := s.load(ctx, a)
	if err != nil {
		return a, err
	}
	_ = store.ApplyMerchantTouchRefresh(ctx, s.d.Pool, a.ID, s.d.Now())
	res, err := l.plugin.Query(ctx, &ap.QueryRequest{Env: l.env, App: s.application(a, l.info)})
	if err != nil {
		return a, upstreamErr(err)
	}
	if res == nil {
		return a, nil
	}
	return s.apply(ctx, a.ID, res, false)
}

// OperateResult 是操作按钮的执行结果。
type OperateResult struct {
	Row *model.ApplyMerchant
	Msg string
	URL string // 本次操作新生成的签约 / 授权链接，只交给操作者
}

// Operate 执行插件的操作按钮（type=action）。调用方必须已经验证过操作者的密码：操作可能签发授权链接或完成签约。
func (s *Service) Operate(ctx context.Context, id, merchantID int64, op string) (*OperateResult, error) {
	a, err := s.Get(ctx, id, merchantID)
	if err != nil {
		return nil, err
	}
	l, err := s.load(ctx, a)
	if err != nil {
		return nil, err
	}
	app := s.application(a, l.info)
	allowed := false
	for _, o := range l.plugin.Operations(app) {
		if o.Key == op && o.Type == "action" {
			allowed = true
		}
	}
	o, ok := l.plugin.(ap.Operator)
	if !allowed || !ok {
		return nil, model.BadRequest("不支持的操作")
	}
	res, msg, err := o.Operate(ctx, &ap.QueryRequest{Env: l.env, App: app}, op)
	if err != nil {
		return nil, upstreamErr(err)
	}
	if res == nil {
		return &OperateResult{Row: a, Msg: msg}, nil
	}
	out := &OperateResult{Row: a, Msg: msg, URL: res.SignURL}
	if a.Status == model.ApplyFinished && res.SignURL != "" {
		return out, nil // 重新授权的链接不写入申请：否则之后每个能看到详情的人都能拿到
	}
	if out.Row, err = s.apply(ctx, id, res, false); err != nil {
		return nil, err
	}
	return out, nil
}

// ---------------------------------------------------------------- 子通道

// subName 生成子通道名称：「进件」+ 申请单号末 8 位 + 商户名称（截断到 30 字）。
func subName(a *model.ApplyMerchant) string {
	no := a.ApplyNo
	if len(no) > 8 {
		no = no[len(no)-8:]
	}
	return truncate("进件"+no+" "+a.MchName, 30)
}

// ensureSubChannel 为已完成的申请创建子通道（以插件给出的覆盖参数），失败时记录原因、不影响申请状态。
func (s *Service) ensureSubChannel(ctx context.Context, a *model.ApplyMerchant) (*model.ApplyMerchant, error) {
	if a.SubChannelID != nil || a.Status != model.ApplyFinished || s.d.SubChannel == nil {
		return a, nil
	}
	ac, err := s.GetChannel(ctx, a.ApplyChannelID)
	if err != nil {
		return a, nil
	}
	info, err := s.openInfo(a)
	if err != nil {
		return a, nil
	}
	cfg := strMap(info[keySubConfig])
	note := ""
	if err := s.requireDirect(ctx, ac.ChannelID); err != nil {
		note = "自动创建子通道失败，请稍后重新查询"
		if be, ok := model.AsBizError(err); ok {
			note = "没有创建子通道：" + be.Msg
		}
	} else if len(cfg) == 0 {
		note = "上游没有返回子商户参数，请手动添加子通道"
	} else {
		name, remark := subName(a), "进件 "+a.ApplyNo+" 自动创建"
		sc, err := s.d.SubChannel.Create(ctx, subchannel.Input{ChannelID: ac.ChannelID, MerchantID: a.MerchantID,
			Name: &name, Config: cfg, Remark: &remark}, false)
		if err != nil {
			var be *model.BizError
			if errors.As(err, &be) {
				note = "自动创建子通道失败：" + be.Msg
			} else {
				note = "自动创建子通道失败，请稍后在详情页重新查询或手动添加"
				s.d.Logger.ErrorContext(ctx, "applyment: 创建子通道失败", "apply_id", a.ID, "err", err.Error())
			}
		} else {
			linked, err := store.ApplyMerchantLinkSubChannel(ctx, s.d.Pool, a.ID, sc.ID)
			if err != nil || !linked {
				// 并发的另一次查询已经关联了子通道：删掉多建的这个
				_, _ = s.d.SubChannel.Delete(ctx, sc.ID, 0)
			}
		}
	}
	ext := extOf(a)
	if note != "" {
		ext["sub_channel_error"] = note
	} else {
		delete(ext, "sub_channel_error")
	}
	if raw, err := json.Marshal(ext); err == nil {
		_, _ = store.ApplyMerchantUpdate(ctx, s.d.Pool, a.ID, store.Fields{"ext": string(raw)})
	}
	return s.Get(ctx, a.ID, 0)
}

// enableSub 重新启用进件子通道；所属通道必须仍是商户直清。
func (s *Service) enableSub(ctx context.Context, subID int64) error {
	sc, err := store.SubChannelGet(ctx, s.d.Pool, subID)
	if err != nil {
		return err
	}
	if err := s.requireDirect(ctx, sc.ChannelID); err != nil {
		return err
	}
	_, err = s.d.SubChannel.SetStatus(ctx, subID, true, 0)
	return err
}

// disableSub 停用申请关联的子通道（取消 / 冻结时）。
func (s *Service) disableSub(ctx context.Context, a *model.ApplyMerchant) {
	if a.SubChannelID == nil || s.d.SubChannel == nil {
		return
	}
	if _, err := s.d.SubChannel.SetStatus(ctx, *a.SubChannelID, false, 0); err != nil {
		s.d.Logger.WarnContext(ctx, "applyment: 停用子通道失败", "apply_id", a.ID, "sub_channel_id", *a.SubChannelID, "err", err.Error())
	}
}

// PayEnabled 返回申请关联的子通道是否启用；没有关联时返回 nil。
func (s *Service) PayEnabled(ctx context.Context, a *model.ApplyMerchant) *bool {
	if a.SubChannelID == nil {
		return nil
	}
	sc, err := store.SubChannelGet(ctx, s.d.Pool, *a.SubChannelID)
	if err != nil {
		return nil
	}
	on := sc.Status == model.SubChannelOn
	return &on
}

// SetPayStatus 开关支付：启停关联的子通道。merchantID 非 0 为商户本人操作：被平台停用的不能自行开启。
func (s *Service) SetPayStatus(ctx context.Context, id, merchantID int64, enabled bool) (*model.ApplyMerchant, error) {
	a, err := s.Get(ctx, id, merchantID)
	if err != nil {
		return nil, err
	}
	if a.Status != model.ApplyFinished {
		return nil, model.Rejected("只有已完成的进件可以开关支付")
	}
	if a.SubChannelID == nil {
		return nil, model.Rejected("该进件尚未关联子通道")
	}
	sc, err := store.SubChannelGet(ctx, s.d.Pool, *a.SubChannelID)
	if err != nil {
		return nil, err
	}
	if merchantID != 0 && enabled && sc.AdminLocked {
		return nil, model.Rejected("支付已被平台关闭，请联系平台")
	}
	if enabled {
		if err := s.requireDirect(ctx, sc.ChannelID); err != nil {
			return nil, err
		}
	}
	if l, err := s.load(ctx, a); err == nil {
		if ps, ok := l.plugin.(ap.PayStatusSetter); ok {
			if err := ps.SetPayStatus(ctx, &ap.QueryRequest{Env: l.env, App: s.application(a, l.info)}, enabled); err != nil {
				return nil, upstreamErr(err)
			}
		}
	}
	actor := int64(0)
	if merchantID != 0 && !enabled {
		actor = merchantID // 商户自己关闭：不加「平台停用」锁
	}
	if _, err := s.d.SubChannel.SetStatus(ctx, sc.ID, enabled, actor); err != nil {
		return nil, err
	}
	return a, nil
}

// ---------------------------------------------------------------- 删除与后台操作

// Delete 删除申请。商户本人只能删除草稿与已取消的；提交结果确认中的任何人都不能删除。
func (s *Service) Delete(ctx context.Context, id, merchantID int64) (*model.ApplyMerchant, error) {
	a, err := s.Get(ctx, id, merchantID)
	if err != nil {
		return nil, err
	}
	if a.Submitting {
		return nil, model.Rejected("提交结果正在确认中，暂不能删除")
	}
	if merchantID != 0 && a.Status != model.ApplyDraft && a.Status != model.ApplyCanceled {
		return nil, model.Rejected("只能删除草稿或已取消的申请")
	}
	if _, err := store.ApplyMerchantDelete(ctx, s.d.Pool, id); err != nil {
		return nil, err
	}
	return a, nil
}

// SetRemark 修改后台备注。
func (s *Service) SetRemark(ctx context.Context, id int64, remark string) (*model.ApplyMerchant, error) {
	remark = strings.TrimSpace(remark)
	if utf8.RuneCountInString(remark) > maxRemarkRunes {
		return nil, model.BadRequest("备注过长（最多 %d 个字）", maxRemarkRunes)
	}
	if _, err := s.Get(ctx, id, 0); err != nil {
		return nil, err
	}
	if _, err := store.ApplyMerchantUpdate(ctx, s.d.Pool, id, store.Fields{"remark": remark}); err != nil {
		return nil, err
	}
	return s.Get(ctx, id, 0)
}

// ChangeMerchant 把申请转给另一个商户（材料文件一并转移）。已关联子通道的不能更换。
func (s *Service) ChangeMerchant(ctx context.Context, id, to int64) (*model.ApplyMerchant, int64, error) {
	a, err := s.Get(ctx, id, 0)
	if err != nil {
		return nil, 0, err
	}
	if a.MerchantID == to {
		return a, a.MerchantID, nil
	}
	if a.SubChannelID != nil {
		return nil, 0, model.Rejected("已创建子通道的申请不能更换商户")
	}
	if a.Submitting {
		return nil, 0, model.Rejected("提交结果正在确认中，暂不能更换商户")
	}
	if _, err := store.MerchantGet(ctx, s.d.Pool, to); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, 0, model.BadRequest("商户不存在")
		}
		return nil, 0, err
	}
	l, err := s.load(ctx, a)
	if err != nil {
		return nil, 0, err
	}
	var ids []int64
	if form, err := l.plugin.Form(ctx, l.env, a.MchType); err == nil {
		for _, sid := range form.FileIDs(l.info) {
			if n, err := strconv.ParseInt(sid, 10, 64); err == nil {
				ids = append(ids, n)
			}
		}
	}
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		cur, err := store.ApplyMerchantGetForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if cur.SubChannelID != nil || cur.Submitting || cur.MerchantID != a.MerchantID {
			return model.Conflict("申请状态已变化，请刷新后重试")
		}
		if err := store.ApplyFilesReassign(ctx, tx, ids, a.MerchantID, to); err != nil {
			return err
		}
		_, err = store.ApplyMerchantUpdate(ctx, tx, id, store.Fields{"merchant_id": to})
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	row, err := s.Get(ctx, id, 0)
	return row, a.MerchantID, err
}

// SetStatus 后台手工改状态。改为已完成时按上游参数创建子通道；改为已取消 / 已冻结时停用子通道。
func (s *Service) SetStatus(ctx context.Context, id int64, status int16, reason string) (*model.ApplyMerchant, int16, error) {
	if !model.ValidApplyStatus(status) {
		return nil, 0, model.BadRequest("状态取值不正确")
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > 500 {
		return nil, 0, model.BadRequest("原因过长")
	}
	a, err := s.Get(ctx, id, 0)
	if err != nil {
		return nil, 0, err
	}
	if a.Submitting {
		return nil, 0, model.Rejected("提交结果正在确认中，请先查询进度")
	}
	if _, err := store.ApplyMerchantUpdate(ctx, s.d.Pool, id, store.Fields{"status": status, "reason": reason}); err != nil {
		return nil, 0, err
	}
	row, err := s.Get(ctx, id, 0)
	if err != nil {
		return nil, 0, err
	}
	switch status {
	case model.ApplyFinished:
		if row.SubChannelID == nil {
			row, err = s.ensureSubChannel(ctx, row)
		} else if a.Status == model.ApplyFrozen || a.Status == model.ApplyCanceled {
			if err := s.enableSub(ctx, *row.SubChannelID); err != nil {
				s.d.Logger.WarnContext(ctx, "applyment: 启用子通道失败", "apply_id", row.ID, "err", err.Error())
			}
		}
	case model.ApplyCanceled, model.ApplyFrozen:
		s.disableSub(ctx, row)
	}
	return row, a.Status, err
}

// ---------------------------------------------------------------- 详情

// Detail 是详情的组装结果。
type Detail struct {
	Row        *model.ApplyMerchant
	Channel    *model.ApplyChannel
	PluginInfo ap.Info
	Form       *ap.Form
	Info       map[string]any // 已脱敏
	Operations []ap.Operation
	PayEnabled *bool
	FormError  string
}

// Detail 组装详情：脱敏后的表单数据、操作按钮。
func (s *Service) Detail(ctx context.Context, a *model.ApplyMerchant) (*Detail, error) {
	d := &Detail{Row: a, Info: map[string]any{}, Operations: []ap.Operation{}, PayEnabled: s.PayEnabled(ctx, a)}
	ac, err := s.GetChannel(ctx, a.ApplyChannelID)
	if err != nil {
		return nil, err
	}
	d.Channel = ac
	p, err := pluginOf(ac.Plugin)
	if err != nil {
		d.FormError = "进件插件未启用"
		return d, nil
	}
	d.PluginInfo = p.Info()
	info, err := s.openInfo(a)
	if err != nil {
		d.FormError = "进件资料无法读取"
		return d, nil
	}
	env, err := s.env(ctx, ac)
	if err != nil {
		d.FormError = "进件渠道参数无法读取"
		return d, nil
	}
	form, err := p.Form(ctx, env, a.MchType)
	if err != nil {
		d.FormError = "表单无法加载"
		return d, nil
	}
	d.Form, d.Info = form, form.Mask(info)
	if ops := p.Operations(s.application(a, info)); ops != nil {
		d.Operations = ops
	}
	return d, nil
}

// List 分页查询进件申请，并返回各状态数量。
func (s *Service) List(ctx context.Context, f store.ApplyMerchantFilter, p store.Page) ([]model.ApplyMerchant, int64, []int64, error) {
	items, total, err := store.ApplyMerchantList(ctx, s.d.Pool, f, p)
	if err != nil {
		return nil, 0, nil, err
	}
	counts, err := store.ApplyMerchantStatusCounts(ctx, s.d.Pool, f)
	if err != nil {
		return nil, 0, nil, err
	}
	return items, total, counts, nil
}

// MchTypeLabel 返回主体类型的中文名。
func MchTypeLabel(plugin, v string) string {
	if p, ok := ap.Get(plugin); ok {
		return p.Info().MchTypeLabel(v)
	}
	return v
}
