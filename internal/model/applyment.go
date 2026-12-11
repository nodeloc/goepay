package model

import (
	"encoding/json"
	"time"

	"github.com/nodeloc/goepay/internal/money"
)

// ---------------------------------------------------------------- 进件（迁移 0008）

// 进件申请状态（apply_merchants.status）。
const (
	ApplyDraft     = 0 // 草稿：尚未提交上游
	ApplyAuditing  = 1 // 已提交 / 审核中
	ApplyToConfirm = 2 // 待账户验证（如微信的汇款验证 / 法人扫码验证）
	ApplyToSign    = 3 // 待签约（或待授权）
	ApplyFinished  = 4 // 已完成：已为商户创建子通道
	ApplyRejected  = 5 // 已驳回：可修改后重新提交
	ApplyCanceled  = 6 // 已取消
	ApplyFrozen    = 7 // 已冻结
)

// ApplyStatusCount 是进件状态的个数（status_counts 的长度）。
const ApplyStatusCount = 8

// 进件渠道状态（apply_channels.status）。
const (
	ApplyChannelOff = 0
	ApplyChannelOn  = 1
)

// 商户管控记录状态（mch_risks.status）。
const (
	MchRiskOpen     = 0 // 处理中
	MchRiskResolved = 1 // 已解除
)

// 余额流水业务类型（balance_records.biz_type）补充：进件费。
// 账本的对方科目为服务收入（INC:SERVICE）：扣费时 借 商户可用余额 / 贷 服务收入，退回时反向。
const (
	BalApplyFee       = "apply_fee"        // 进件费：首次成功提交上游时从余额扣除
	BalApplyFeeReturn = "apply_fee_return" // 进件费退回：上游明确拒绝受理首次提交时退回
)

// 管理员权限点补充。
const (
	PermApplymentView    = "applyment.view"    // 查看进件渠道、进件申请与材料、商户管控记录
	PermApplymentOperate = "applyment.operate" // 进件渠道配置、代填 / 提交 / 查询 / 改状态 / 删除 / 开关支付、管控记录处理
)

// ApplyChannel 对应 apply_channels。
type ApplyChannel struct {
	ID          int64        `db:"id" json:"id"`
	Plugin      string       `db:"plugin" json:"plugin"`
	ChannelID   int64        `db:"channel_id" json:"channel_id"`
	Name        string       `db:"name" json:"name"`
	Description string       `db:"description" json:"description"`
	Price       money.Amount `db:"price" json:"price"`
	Sort        int          `db:"sort" json:"sort"`
	GroupIDs    []int64      `db:"group_ids" json:"group_ids"`
	Status      int16        `db:"status" json:"status"`
	Config      string       `db:"config" json:"-"` // 密文
	CreatedAt   time.Time    `db:"created_at" json:"created_at"`
	UpdatedAt   time.Time    `db:"updated_at" json:"updated_at"`
}

// VisibleTo 判断商户组 groupID 能否看到该渠道（group_ids 为空 = 全部可见）。
func (c *ApplyChannel) VisibleTo(groupID int64) bool {
	if len(c.GroupIDs) == 0 {
		return true
	}
	for _, g := range c.GroupIDs {
		if g == groupID {
			return true
		}
	}
	return false
}

// ApplyMerchant 对应 apply_merchants（一张进件申请）。
type ApplyMerchant struct {
	ID             int64           `db:"id" json:"id"`
	ApplyChannelID int64           `db:"apply_channel_id" json:"apply_channel_id"`
	MerchantID     int64           `db:"merchant_id" json:"merchant_id"`
	ApplyNo        string          `db:"apply_no" json:"apply_no"`
	ThirdID        string          `db:"third_id" json:"third_id"`
	MchType        string          `db:"mch_type" json:"mch_type"`
	MchName        string          `db:"mch_name" json:"mch_name"`
	SubMchID       string          `db:"sub_mchid" json:"sub_mchid"`
	Status         int16           `db:"status" json:"status"`
	Submitting     bool            `db:"submitting" json:"submitting"`
	Paid           bool            `db:"paid" json:"paid"`
	Fee            money.Amount    `db:"fee" json:"fee"`
	Info           string          `db:"info" json:"-"` // 密文
	Ext            json.RawMessage `db:"ext" json:"ext"`
	Reason         string          `db:"reason" json:"reason"`
	Remark         string          `db:"remark" json:"remark"`
	SubChannelID   *int64          `db:"sub_channel_id" json:"sub_channel_id"`
	RefreshAt      *time.Time      `db:"refresh_at" json:"refresh_at"`
	CreatedAt      time.Time       `db:"created_at" json:"created_at"`
	UpdatedAt      time.Time       `db:"updated_at" json:"updated_at"`
}

// ApplyFile 对应 apply_files（加密存储的进件材料）。
type ApplyFile struct {
	ID             int64     `db:"id" json:"id"`
	MerchantID     int64     `db:"merchant_id" json:"merchant_id"`
	ApplyChannelID int64     `db:"apply_channel_id" json:"apply_channel_id"`
	Kind           string    `db:"kind" json:"kind"`
	Name           string    `db:"name" json:"name"`
	Mime           string    `db:"mime" json:"mime"`
	Size           int       `db:"size" json:"size"`
	SHA256         string    `db:"sha256" json:"-"`
	Data           []byte    `db:"data" json:"-"` // 密文
	UpstreamID     string    `db:"upstream_id" json:"-"`
	CreatedAt      time.Time `db:"created_at" json:"created_at"`
}

// MchRisk 对应 mch_risks（上游推送的商户管控 / 违规处置记录）。
type MchRisk struct {
	ID         int64      `db:"id" json:"id"`
	ChannelID  int64      `db:"channel_id" json:"channel_id"`
	MerchantID int64      `db:"merchant_id" json:"merchant_id"`
	SubMchID   string     `db:"sub_mchid" json:"sub_mchid"`
	MchName    string     `db:"mch_name" json:"mch_name"`
	ThirdID    string     `db:"third_id" json:"third_id"`
	RiskType   string     `db:"risk_type" json:"risk_type"`
	RiskDesc   string     `db:"risk_desc" json:"risk_desc"`
	PunishType string     `db:"punish_type" json:"punish_type"`
	PunishDesc string     `db:"punish_desc" json:"punish_desc"`
	PunishAt   *time.Time `db:"punish_at" json:"punish_at"`
	RecoverWay string     `db:"recover_way" json:"recover_way"`
	RecoverURL string     `db:"recover_url" json:"recover_url"`
	Status     int16      `db:"status" json:"status"`
	Raw        string     `db:"raw" json:"-"` // 密文
	CreatedAt  time.Time  `db:"created_at" json:"created_at"`
	UpdatedAt  time.Time  `db:"updated_at" json:"updated_at"`
}

var (
	applyStatusNames = map[int]string{
		ApplyDraft: "草稿", ApplyAuditing: "审核中", ApplyToConfirm: "待账户验证", ApplyToSign: "待签约",
		ApplyFinished: "已完成", ApplyRejected: "已驳回", ApplyCanceled: "已取消", ApplyFrozen: "已冻结",
	}
	mchRiskStatusNames = map[int]string{MchRiskOpen: "处理中", MchRiskResolved: "已解除"}
)

func ApplyStatusName(v int16) string   { return lookup(applyStatusNames, v) }
func MchRiskStatusName(v int16) string { return lookup(mchRiskStatusNames, v) }

// ValidApplyStatus 判断进件状态取值是否合法。
func ValidApplyStatus(v int16) bool { return v >= ApplyDraft && v <= ApplyFrozen }

func init() {
	balBizNames[BalApplyFee] = "进件费"
	balBizNames[BalApplyFeeReturn] = "进件费退回"

	RegisterPerms(
		PermDef{PermApplymentView, "进件", "查看进件渠道、进件申请与材料、商户管控记录"},
		PermDef{PermApplymentOperate, "进件", "进件渠道配置、代填/提交/查询/改状态/删除进件、开关支付、处理管控记录"},
	)
}
