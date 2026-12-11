package growth

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 实名认证（人工审核）：商户提交个人 / 企业的文本资料，后台审核通过或驳回。不做证件图片上传与 OCR / 人脸。
//
//   - 证件号、统一社会信用代码用主密钥加密后落库（enc:v1:），另存遮挡值用于展示、带密钥的散列用于查重；
//     明文只在后台「查看完整证件号」时解密返回（需要审核权限，逐次写审计日志），日志与审计详情里从不出现；
//   - 每个商户同一时间最多一条待审核申请、一条生效的实名；新的申请通过后，旧的实名自动失效；
//   - 「未实名是否允许收款 / 结算」由系统设置决定，通过功能门禁（gate.go）维护商户的收款、结算、代付开关来生效。

// mac 用途（与其它模块的散列互不通用）。
const (
	macIDNo   = "growth/realname/id_no"
	macCorpNo = "growth/realname/corp_no"
)

// RealnameInput 是商户提交实名的入参。MerchantID 必须来自会话。
type RealnameInput struct {
	MerchantID int64
	Kind       int16  // model.RealnamePersonal / RealnameCorp
	Name       string // 姓名（企业为法定代表人或经办人）
	IDType     int16  // model.IDTypeResident / IDTypePassport / IDTypeOther
	IDNo       string
	CorpName   string // 企业认证必填
	CorpNo     string // 统一社会信用代码（或 15 位注册号），企业认证必填
	IP         string
}

// residentIDValid 校验 18 位居民身份证号码的格式与校验位（GB 11643）。
func residentIDValid(id string) bool {
	if len(id) != 18 {
		return false
	}
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	const checks = "10X98765432"
	sum := 0
	for i := 0; i < 17; i++ {
		c := id[i]
		if c < '0' || c > '9' {
			return false
		}
		sum += int(c-'0') * weights[i]
	}
	if id[17] != checks[sum%11] {
		return false
	}
	// 出生日期必须是合法日期
	_, err := time.Parse("20060102", id[6:14])
	return err == nil
}

func alnum(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return s != ""
}

// maskIDNo 遮挡证件号：18 位的保留前 3 位与后 4 位，其它长度保留首尾各 2 位。
func maskIDNo(s string) string {
	n := len(s)
	switch {
	case n == 0:
		return ""
	case n == 18:
		return s[:3] + strings.Repeat("*", 11) + s[14:]
	case n > 6:
		return s[:2] + strings.Repeat("*", n-4) + s[n-2:]
	default:
		return strings.Repeat("*", n)
	}
}

// maskCorpNo 遮挡统一社会信用代码：保留前 4 位与后 4 位。
func maskCorpNo(s string) string {
	if n := len(s); n > 8 {
		return s[:4] + strings.Repeat("*", n-8) + s[n-4:]
	}
	return strings.Repeat("*", len(s))
}

func (in *RealnameInput) normalize(corpOpen bool) error {
	var err error
	if in.Kind != model.RealnamePersonal && in.Kind != model.RealnameCorp {
		return model.BadRequest("认证类型取值无效")
	}
	if in.Kind == model.RealnameCorp && !corpOpen {
		return model.Rejected("暂不支持企业认证")
	}
	if in.Name, err = cleanText("姓名", in.Name, 50); err != nil {
		return err
	}
	if len([]rune(in.Name)) < 2 {
		return model.BadRequest("请填写真实姓名")
	}
	if in.IDType == 0 {
		in.IDType = model.IDTypeResident
	}
	in.IDNo = strings.ToUpper(strings.TrimSpace(in.IDNo))
	switch in.IDType {
	case model.IDTypeResident:
		if !residentIDValid(in.IDNo) {
			return model.BadRequest("身份证号码不正确")
		}
	case model.IDTypePassport, model.IDTypeOther:
		if len(in.IDNo) < 5 || len(in.IDNo) > 30 || !alnum(in.IDNo) {
			return model.BadRequest("证件号码应为 5~30 位字母或数字")
		}
	default:
		return model.BadRequest("证件类型取值无效")
	}
	if in.Kind == model.RealnamePersonal {
		in.CorpName, in.CorpNo = "", ""
		return nil
	}
	if in.CorpName, err = cleanText("企业名称", in.CorpName, 100); err != nil {
		return err
	}
	if len([]rune(in.CorpName)) < 2 {
		return model.BadRequest("请填写企业名称")
	}
	in.CorpNo = strings.ToUpper(strings.TrimSpace(in.CorpNo))
	if !(len(in.CorpNo) == 18 || len(in.CorpNo) == 15) || !alnum(in.CorpNo) {
		return model.BadRequest("统一社会信用代码应为 18 位字母数字（或 15 位注册号）")
	}
	return nil
}

func (s *Service) realnameOpen(ctx context.Context) bool {
	return s.d.Conf.GetBool(ctx, sysconf.KeyRealnameOpen)
}

// SubmitRealname 提交一条实名申请（待审核）。调用方应先完成登录密码的二次验证。
// 已有待审核的申请时返回 409；已通过实名的商户可以再次提交（如个人升级为企业），新申请通过后旧实名失效。
func (s *Service) SubmitRealname(ctx context.Context, in RealnameInput) (*model.RealnameApplication, error) {
	if !s.realnameOpen(ctx) {
		return nil, model.ErrFeatureClosed.WithMsg("实名认证暂未开放")
	}
	if err := in.normalize(s.d.Conf.GetBool(ctx, sysconf.KeyRealnameCorpOpen)); err != nil {
		return nil, err
	}
	a := &model.RealnameApplication{
		MerchantID: in.MerchantID, Kind: in.Kind, Name: in.Name, IDType: in.IDType,
		IDNoMask: maskIDNo(in.IDNo), IDNoHash: s.d.Secret.MAC(macIDNo, in.IDNo),
		CorpName: in.CorpName, Status: model.RealnamePending, CreatedAt: s.now(),
	}
	var err error
	if a.IDNo, err = s.d.Secret.Seal(in.IDNo); err != nil {
		return nil, err
	}
	if in.CorpNo != "" {
		if a.CorpNo, err = s.d.Secret.Seal(in.CorpNo); err != nil {
			return nil, err
		}
		a.CorpNoMask, a.CorpNoHash = maskCorpNo(in.CorpNo), s.d.Secret.MAC(macCorpNo, in.CorpNo)
	}
	if err := store.RealnameInsert(ctx, s.d.Pool, a); err != nil {
		if db.IsUniqueViolation(err) {
			return nil, model.Conflict("已有一条待审核的实名申请，请等待审核结果或先撤回")
		}
		return nil, err
	}
	s.audit(ctx, in.MerchantID, in.IP, ActionRealnameSubmit, idStr(a.ID), map[string]any{"kind": a.Kind})
	return a, nil
}

// WithdrawRealname 撤回商户自己待审核的实名申请；没有待审核申请返回 404。
func (s *Service) WithdrawRealname(ctx context.Context, merchantID int64, ip string) error {
	last, err := store.RealnameLatest(ctx, s.d.Pool, merchantID)
	if err != nil {
		return err
	}
	if last == nil || last.Status != model.RealnamePending {
		return model.NotFound("没有待审核的实名申请")
	}
	ok, err := store.RealnameSetStatus(ctx, s.d.Pool, last.ID, model.RealnamePending, model.RealnameWithdrawn, "", "", s.now())
	if err != nil {
		return err
	}
	if !ok {
		return model.Conflict("申请已被审核，请刷新查看结果")
	}
	s.audit(ctx, merchantID, ip, ActionRealnameCancel, idStr(last.ID), nil)
	return nil
}

// RealnameState 是商户的实名状态汇总。
type RealnameState struct {
	Open          bool                       `json:"open"`
	CorpOpen      bool                       `json:"corp_open"`
	RequirePay    bool                       `json:"require_pay"`    // 未实名禁止收款
	RequireSettle bool                       `json:"require_settle"` // 未实名禁止结算与代付
	Verified      bool                       `json:"verified"`
	Current       *model.RealnameApplication `json:"-"` // 当前生效的实名
	Latest        *model.RealnameApplication `json:"-"` // 最近一次申请（可能就是 Current）
	Gates         []model.MerchantGate       `json:"-"` // 被系统规则关掉的开关
}

// RealnameState 返回商户的实名状态。
func (s *Service) RealnameState(ctx context.Context, merchantID int64) (*RealnameState, error) {
	c := s.d.Conf
	st := &RealnameState{
		Open: s.realnameOpen(ctx), CorpOpen: c.GetBool(ctx, sysconf.KeyRealnameCorpOpen),
		RequirePay: c.GetBool(ctx, sysconf.KeyRealnameRequirePay), RequireSettle: c.GetBool(ctx, sysconf.KeyRealnameRequireSettle),
	}
	var err error
	if st.Current, err = store.RealnameApproved(ctx, s.d.Pool, merchantID); err != nil {
		return nil, err
	}
	if st.Latest, err = store.RealnameLatest(ctx, s.d.Pool, merchantID); err != nil {
		return nil, err
	}
	if st.Gates, err = store.GatesOfMerchant(ctx, s.d.Pool, merchantID); err != nil {
		return nil, err
	}
	st.Verified = st.Current != nil
	return st, nil
}

// ---------------------------------------------------------------- 后台审核

// RealnameDetail 是后台查看的一条实名申请及其查重信息。
type RealnameDetail struct {
	App          *model.RealnameApplication
	SameIDOthers int64 // 使用同一证件号且已通过实名的其它商户数量
}

// RealnameDetail 读取一条实名申请（证件号仍是遮挡值）。
func (s *Service) RealnameDetail(ctx context.Context, id int64) (*RealnameDetail, error) {
	a, err := store.RealnameGet(ctx, s.d.Pool, id)
	if err != nil {
		return nil, notFound(err, "实名申请不存在")
	}
	n, err := store.RealnameApprovedCountByHash(ctx, s.d.Pool, a.IDNoHash, a.MerchantID)
	if err != nil {
		return nil, err
	}
	return &RealnameDetail{App: a, SameIDOthers: n}, nil
}

// RevealRealname 解密返回一条实名申请的完整证件号与统一社会信用代码。调用方必须校验审核权限并写审计日志。
func (s *Service) RevealRealname(ctx context.Context, id int64) (idNo, corpNo string, err error) {
	a, err := store.RealnameGet(ctx, s.d.Pool, id)
	if err != nil {
		return "", "", notFound(err, "实名申请不存在")
	}
	if a.IDNo != "" {
		if idNo, err = s.d.Secret.Open(a.IDNo); err != nil {
			return "", "", err
		}
	}
	if a.CorpNo != "" {
		if corpNo, err = s.d.Secret.Open(a.CorpNo); err != nil {
			return "", "", err
		}
	}
	return idNo, corpNo, nil
}

// ApproveRealname 审核通过一条待审核的申请：该商户原先生效的实名（如有）同时失效。
func (s *Service) ApproveRealname(ctx context.Context, id int64, reviewer string) (*model.RealnameApplication, error) {
	return s.reviewRealname(ctx, id, model.RealnameApproved, "", reviewer)
}

// RejectRealname 驳回一条待审核的申请；原因必填。
func (s *Service) RejectRealname(ctx context.Context, id int64, reason, reviewer string) (*model.RealnameApplication, error) {
	reason, err := cleanText("驳回原因", reason, maxReasonLen)
	if err != nil {
		return nil, err
	}
	if reason == "" {
		return nil, model.BadRequest("请填写驳回原因")
	}
	return s.reviewRealname(ctx, id, model.RealnameRejected, reason, reviewer)
}

func (s *Service) reviewRealname(ctx context.Context, id int64, to int16, reason, reviewer string) (*model.RealnameApplication, error) {
	var merchantID int64
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		a, err := store.RealnameGetForUpdate(ctx, tx, id)
		if err != nil {
			return notFound(err, "实名申请不存在")
		}
		if a.Status != model.RealnamePending {
			return model.Conflict("申请当前状态为「%s」，不能再审核", model.RealnameStatusName(a.Status))
		}
		merchantID = a.MerchantID
		now := s.now()
		if to == model.RealnameApproved {
			if _, err := store.RealnameRevokeApproved(ctx, tx, a.MerchantID, "已被新的认证替代", reviewer, now); err != nil {
				return err
			}
		}
		ok, err := store.RealnameSetStatus(ctx, tx, id, model.RealnamePending, to, reason, reviewer, now)
		if err != nil {
			return err
		}
		if !ok {
			return model.Conflict("申请状态已变化，请刷新后重试")
		}
		return nil
	})
	if err != nil {
		if db.IsUniqueViolation(err) {
			return nil, model.Conflict("该商户的实名状态刚刚发生变化，请刷新后重试")
		}
		return nil, err
	}
	if to == model.RealnameApproved {
		s.reconcileAfter(ctx, merchantID)
	}
	return store.RealnameGet(ctx, s.d.Pool, id)
}

// RevokeRealname 由后台撤销商户当前生效的实名（含豁免）；原因必填。没有生效的实名返回 404。
func (s *Service) RevokeRealname(ctx context.Context, merchantID int64, reason, reviewer string) error {
	reason, err := cleanText("原因", reason, maxReasonLen)
	if err != nil {
		return err
	}
	if reason == "" {
		return model.BadRequest("请填写原因")
	}
	ok, err := store.RealnameRevokeApproved(ctx, s.d.Pool, merchantID, "后台撤销："+reason, reviewer, s.now())
	if err != nil {
		return err
	}
	if !ok {
		return model.NotFound("该商户没有生效的实名认证")
	}
	s.reconcileAfter(ctx, merchantID)
	return nil
}

// ExemptRealname 由后台豁免商户的实名要求（如迁移过来的老商户）：写入一条类型为「后台豁免」的已通过记录。
// 商户已有生效的实名时返回 409。原因必填。
func (s *Service) ExemptRealname(ctx context.Context, merchantID int64, reason, reviewer string) (*model.RealnameApplication, error) {
	reason, err := cleanText("原因", reason, maxReasonLen)
	if err != nil {
		return nil, err
	}
	if reason == "" {
		return nil, model.BadRequest("请填写原因")
	}
	if _, err := store.MerchantGet(ctx, s.d.Pool, merchantID); err != nil {
		return nil, notFound(err, "商户不存在")
	}
	now := s.now()
	a := &model.RealnameApplication{
		MerchantID: merchantID, Kind: model.RealnameExempt, IDType: model.IDTypeOther, Status: model.RealnameApproved,
		Reason: reason, Reviewer: reviewer, ReviewedAt: &now, CreatedAt: now,
	}
	if err := store.RealnameInsert(ctx, s.d.Pool, a); err != nil {
		if db.IsUniqueViolation(err) {
			return nil, model.Conflict("该商户已有生效的实名认证")
		}
		return nil, err
	}
	s.reconcileAfter(ctx, merchantID)
	return a, nil
}
