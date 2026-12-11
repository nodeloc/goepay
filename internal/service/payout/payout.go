// Package payout 实现结算与代付：商户申请结算、自动结算、批次、完成 / 驳回、一键打款、代付转账及其查询。
//
// 规则见 docs/architecture.md 4.5。要点：
//   - 余额变更只经 ledger.Change，且与业务写入处于同一事务；
//   - 结算：事务内锁商户行 → 校验 → 插入结算单 → 扣余额（流水的 trade_no 为 SettleNo(结算单 ID)）；
//     驳回在事务内锁结算单行并把金额全额退回，状态闸门保证只退一次；
//   - 代付以 (merchant_id, out_biz_no) 幂等：事务内先插入代付单（唯一索引兜底）再扣余额，重复提交只返回已有单据；
//   - 上游调用遵守三态约定：明确成功 / 明确失败（退回余额）/ 结果未知（保持处理中，由 transfer_query 任务收敛）；
//   - 代付单的终态迁移统一走 finish：锁代付单行 + 「处理中」闸门，退回只发生一次；结算打款的代付单会回写结算单状态。
//
// 文件组织：payout.go 服务与配置读取；settle.go 结算；transfer.go 代付；chan.go 通道装载。
package payout

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/idgen"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// Deps 是服务依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time

	Cfg    *config.Config
	IDGen  *idgen.Generator
	Ledger *ledger.Service
	HTTP   *http.Client // 上游通道请求

	// OutflowGate（可选）检查商户资金能否转出本商户（系统门禁：未实名 / 保证金未缴足、结算开关等），
	// 装配时取 growth.Service.CheckOutflow（见 SetOutflowGate）。为 nil 时商户代付只检查商户状态与结算开关。
	OutflowGate func(ctx context.Context, q db.Querier, merchantID int64) error
}

// Service 是结算与代付服务。
type Service struct {
	d Deps
}

// SetOutflowGate 设置 Deps.OutflowGate（装配时调用，须在开始接收请求之前）。
func (s *Service) SetOutflowGate(fn func(ctx context.Context, q db.Querier, merchantID int64) error) {
	s.d.OutflowGate = fn
}

// New 创建结算与代付服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

// 结算方式开关（系统设置 settle_open）。
const (
	SettleOff    = 0 // 关闭结算
	SettleAuto   = 1 // 每日自动结算
	SettleManual = 2 // 商户手动申请
	SettleBoth   = 3 // 自动 + 手动
)

// GroupSettings 是商户组级的结算 / 代付参数覆盖（merchant_groups.settings 中本模块识别的键）。
// nil 字段表示沿用系统设置；JSON 中金额为元字符串、费率为百分比字符串，例如 {"settle_rate_bp":"0.50","settle_fee_min":"1.00"}。
type GroupSettings struct {
	SettleRateBP    *money.BP     `json:"settle_rate_bp,omitempty"`
	SettleFeeMin    *money.Amount `json:"settle_fee_min,omitempty"`
	SettleFeeMax    *money.Amount `json:"settle_fee_max,omitempty"`
	SettleMinAmount *money.Amount `json:"settle_min_amount,omitempty"`
	TransferRateBP  *money.BP     `json:"transfer_rate_bp,omitempty"`
	TransferFeeMin  *money.Amount `json:"transfer_fee_min,omitempty"`
}

// ParseGroupSettings 解析商户组设置中本模块识别的键；其它键忽略。空值返回零值。
func ParseGroupSettings(raw json.RawMessage) (GroupSettings, error) {
	var gs GroupSettings
	if len(raw) == 0 || string(raw) == "null" {
		return gs, nil
	}
	if err := json.Unmarshal(raw, &gs); err != nil {
		return GroupSettings{}, model.BadRequest("商户组设置格式不正确")
	}
	return gs, nil
}

// groupSettings 读取商户所在组的覆盖配置；组不存在或设置无法解析时按「无覆盖」处理（只记日志）。
func (s *Service) groupSettings(ctx context.Context, q db.Querier, groupID int64) GroupSettings {
	g, err := store.GroupGet(ctx, q, groupID)
	if err != nil {
		return GroupSettings{}
	}
	gs, err := ParseGroupSettings(g.Settings)
	if err != nil {
		s.d.Logger.WarnContext(ctx, "payout: 商户组设置无法解析，已忽略", "group_id", groupID)
		return GroupSettings{}
	}
	return gs
}

// SettleNo 返回结算单在余额流水（balance_records.trade_no）中使用的业务单号。
func SettleNo(id int64) string { return strconv.FormatInt(id, 10) }

// calcFee 计算手续费：amount × rate，夹在 [min, max] 内（max 为 0 表示不封顶）。
func calcFee(amount money.Amount, rate money.BP, min, max money.Amount) money.Amount {
	fee := amount.MulBP(rate)
	if fee < min {
		fee = min
	}
	if max > 0 && fee > max {
		fee = max
	}
	if fee < 0 {
		fee = 0
	}
	return fee
}

func bizNotFound(err error, msg string) error {
	if errors.Is(err, store.ErrNotFound) {
		return model.NotFound(msg)
	}
	return err
}
