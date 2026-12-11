package model

import (
	"slices"
	"sync"
)

// 管理员权限点。命名规则：<模块>.<动作>；路由级中间件 auth.RequireAdmin(perms...) 校验。
// 超级管理员（is_super）拥有全部权限，且只有超管能管理管理员账号与查看密钥类配置。
//
// 新增功能模块时，在各自的文件里用 RegisterPerms 追加权限点（见本文件 init），不要改动已有定义。
const (
	PermDashboardView = "dashboard.view" // 仪表盘与交易统计

	PermOrderView    = "order.view"    // 查看订单、通知记录
	PermOrderOperate = "order.operate" // 补单、重发通知、冻结/解冻、关闭订单
	PermOrderRefund  = "order.refund"  // 订单退款

	PermMerchantView    = "merchant.view"    // 查看商户、商户组、域名、邀请码
	PermMerchantEdit    = "merchant.edit"    // 新增/编辑商户、商户组、审核域名、管理邀请码
	PermMerchantBalance = "merchant.balance" // 调整商户余额、查看资金明细
	// PermMerchantSecurity 是商户安全设置（高危）：重置登录密码 / API 密钥 / 二次验证、设置 RSA 公钥、
	// 开关代付与密钥登录、修改结算账户。这些操作还要求再次输入本人登录密码，并写审计。
	// 升级时不会自动授予已有的普通管理员（超管天然拥有）。
	PermMerchantSecurity = "merchant.security"

	PermChannelView = "channel.view" // 查看支付方式、通道、轮询组、公众号/小程序
	PermChannelEdit = "channel.edit" // 编辑支付方式、通道（含密钥参数）、轮询组、公众号/小程序

	PermSettleView    = "settle.view"    // 查看结算记录
	PermSettleOperate = "settle.operate" // 生成批次、标记完成、驳回、打款

	PermTransferView    = "transfer.view"    // 查看代付记录
	PermTransferOperate = "transfer.operate" // 发起代付、查询通道余额

	PermComplaintView    = "complaint.view"    // 查看投诉
	PermComplaintOperate = "complaint.operate" // 回复、处理投诉

	PermRiskManage = "risk.manage" // 黑名单、风控记录

	PermSystemConfig = "system.config" // 系统设置、公告、定时任务
	PermSystemAdmin  = "system.admin"  // 管理员与权限（仅超管可授予）
	PermSystemLog    = "system.log"    // 操作日志
)

// PermDef 描述一个权限点，供后台「管理员与权限」页渲染勾选框。
type PermDef struct {
	Key   string `json:"key"`
	Group string `json:"group"` // 模块中文名
	Title string `json:"title"` // 权限中文说明
}

var (
	permMu   sync.RWMutex
	permDefs []PermDef
	permSet  = map[string]struct{}{}
)

// RegisterPerms 追加权限点定义（通常在 init 中调用）；重复的 Key 会 panic（属于编程错误）。
func RegisterPerms(defs ...PermDef) {
	permMu.Lock()
	defer permMu.Unlock()
	for _, d := range defs {
		if d.Key == "" {
			panic("model: 权限点 Key 不能为空")
		}
		if _, dup := permSet[d.Key]; dup {
			panic("model: 重复的权限点 " + d.Key)
		}
		permSet[d.Key] = struct{}{}
		permDefs = append(permDefs, d)
	}
}

func init() {
	RegisterPerms(
		PermDef{PermDashboardView, "概览", "查看仪表盘与交易统计"},

		PermDef{PermOrderView, "订单", "查看订单与通知记录"},
		PermDef{PermOrderOperate, "订单", "补单、重发通知、冻结/解冻、关闭订单"},
		PermDef{PermOrderRefund, "订单", "订单退款"},

		PermDef{PermMerchantView, "商户", "查看商户、商户组、授权域名、邀请码"},
		PermDef{PermMerchantEdit, "商户", "新增/编辑商户与商户组、审核域名、管理邀请码"},
		PermDef{PermMerchantBalance, "商户", "调整商户余额、查看资金明细"},
		PermDef{PermMerchantSecurity, "商户", "商户安全设置（高危）：重置登录密码/API 密钥/二次验证、设置 RSA 公钥、开关代付与密钥登录、修改结算账户；每次需再次输入本人密码"},

		PermDef{PermChannelView, "通道", "查看支付方式、支付通道、轮询组、公众号/小程序"},
		PermDef{PermChannelEdit, "通道", "编辑支付方式、支付通道（含密钥参数）、轮询组、公众号/小程序"},

		PermDef{PermSettleView, "结算", "查看结算记录"},
		PermDef{PermSettleOperate, "结算", "生成批次、标记完成、驳回、一键打款"},

		PermDef{PermTransferView, "代付", "查看代付记录"},
		PermDef{PermTransferOperate, "代付", "发起代付、查询通道余额"},

		PermDef{PermComplaintView, "投诉", "查看投诉"},
		PermDef{PermComplaintOperate, "投诉", "回复与处理投诉"},

		PermDef{PermRiskManage, "风控", "管理黑名单、查看风控记录"},

		PermDef{PermSystemConfig, "系统", "系统设置、公告、定时任务"},
		PermDef{PermSystemAdmin, "系统", "管理员与权限（仅超级管理员可授予）"},
		PermDef{PermSystemLog, "系统", "查看操作日志"},
	)
}

// AllPerms 返回全部权限点定义（按注册顺序）。
func AllPerms() []PermDef {
	permMu.RLock()
	defer permMu.RUnlock()
	return slices.Clone(permDefs)
}

// ValidPerm 判断权限点是否已定义。
func ValidPerm(key string) bool {
	permMu.RLock()
	defer permMu.RUnlock()
	_, ok := permSet[key]
	return ok
}

// InvalidPerms 返回 keys 中未定义的权限点（保存管理员权限前校验用）。
func InvalidPerms(keys []string) []string {
	var bad []string
	for _, k := range keys {
		if !ValidPerm(k) {
			bad = append(bad, k)
		}
	}
	return bad
}

// HasPerms 判断是否拥有 need 中的全部权限；超管恒为 true。
func HasPerms(isSuper bool, owned []string, need ...string) bool {
	if isSuper {
		return true
	}
	for _, n := range need {
		if !slices.Contains(owned, n) {
			return false
		}
	}
	return true
}
