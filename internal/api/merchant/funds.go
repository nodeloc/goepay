package merchant

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/payout"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// ---------------------------------------------------------------- 结算

// settleConfig GET /settle/config[?amount=]：结算规则、当前结算账号与试算（amount 不传 = 全部余额）。
func (h *handler) settleConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m := current(r)
	amount, err := queryAmount(r, "amount")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var amt money.Amount
	if amount != nil {
		amt = *amount
	}
	quote, err := h.a.Payout.SettleQuote(ctx, m.ID, amt)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pending, err := store.SettlementSumByStatus(ctx, h.a.Pool, m.ID, model.SettlePending)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, struct {
		*payout.SettleQuote
		SettleStatus  int16        `json:"settle_status"`   // 商户的结算开关：0 关闭 1 正常
		AccountTypes  []int16      `json:"account_types"`   // 设置结算账号时可选的收款方式
		PendingCount  int64        `json:"pending_count"`   // 待打款的结算单数
		PendingAmount money.Amount `json:"pending_amount"`  // 待打款金额（实际到账口径）
		HasPassword   bool         `json:"has_password"`    // 修改结算账号需要登录密码
		AccountFilled bool         `json:"account_filled"`  // 是否已填写结算账号
		MerchantState int16        `json:"merchant_status"` // 商户状态
	}{
		SettleQuote: quote, SettleStatus: m.SettleStatus, AccountTypes: h.a.Account.AllowedSettleTypes(ctx),
		PendingCount: pending.Count, PendingAmount: pending.RealAmount, HasPassword: m.PasswordHash != "",
		AccountFilled: m.SettleAccount != "", MerchantState: m.Status,
	})
}

type settleAccountReq struct {
	SettleType    int16  `json:"settle_type"`
	SettleAccount string `json:"settle_account"`
	SettleName    string `json:"settle_name"`
	Password      string `json:"password"`
}

// settleAccount PUT /settle/account：设置结算账号（二次验证登录密码）。
func (h *handler) settleAccount(w http.ResponseWriter, r *http.Request) {
	var in settleAccountReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	m, err := h.a.Account.SetSettleAccount(r.Context(), auth.MerchantID(r.Context()), account.SettleAccountInput{
		SettleType: in.SettleType, Account: in.SettleAccount, Name: in.SettleName, Password: in.Password, IP: httpx.ClientIP(r),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"settle_type": m.SettleType, "settle_account": m.SettleAccount, "settle_name": m.SettleName})
}

type settleApplyReq struct {
	Amount   *money.Amount `json:"amount"` // 不传或 0 = 结算全部余额
	Password string        `json:"password"`
}

// settleApply POST /settle/apply：申请结算（二次验证登录密码：资金离开平台的操作不能只凭一个被盗用的会话完成）。
// 规则（开关、门槛、手续费、账号）由 payout.ApplySettle 校验。
func (h *handler) settleApply(w http.ResponseWriter, r *http.Request) {
	var in settleApplyReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var amount money.Amount
	if in.Amount != nil {
		amount = *in.Amount
	}
	if amount < 0 || amount > money.MaxAmount {
		httpx.Fail(w, r, model.BadRequest("结算金额不正确"))
		return
	}
	mid := auth.MerchantID(r.Context())
	if err := h.a.Account.Reauth(r.Context(), mid, in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	st, err := h.a.Payout.ApplySettle(r.Context(), mid, amount)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if st.MerchantID != mid {
		httpx.Fail(w, r, model.NotFound("结算单不存在"))
		return
	}
	h.a.Auth.Audit(r, "merchant.settle.apply", strconv.FormatInt(st.ID, 10), map[string]any{"amount": st.Amount.String(), "fee": st.Fee.String()})
	httpx.OK(w, toSettlement(st))
}

// settlementList GET /settlements：结算记录。参数：status、created_from、created_to。
func (h *handler) settlementList(w http.ResponseWriter, r *http.Request) {
	f := store.SettlementFilter{MerchantID: auth.MerchantID(r.Context())}
	var err error
	if f.Status, err = queryInt16(r, "status"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = queryTimeRange(r, "created_from", "created_to"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	items, total, err := store.SettlementList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.Paged(w, toSettlements(items), total, p)
}

// settlementDetail GET /settlements/{id}。非本人结算单返回 404。
func (h *handler) settlementDetail(w http.ResponseWriter, r *http.Request) {
	st, err := h.a.Account.SettlementOf(r.Context(), auth.MerchantID(r.Context()), pathID(r, "id"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, toSettlement(st))
}

// ---------------------------------------------------------------- 代付转账

type option struct {
	Value any    `json:"value"`
	Label string `json:"label"`
}

var transferTypeLabels = map[string]string{
	payout.TransferAlipay: "支付宝", payout.TransferWxpay: "微信", payout.TransferQQ: "QQ 钱包", payout.TransferBank: "银行卡",
}

// transferConfig GET /transfers/config[?amount=]：代付开关、费率、限额与可用的代付方式；带 amount 时返回该金额的手续费试算。
func (h *handler) transferConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m := current(r)
	conf := h.a.Conf
	open := conf.GetBool(ctx, sysconf.KeyTransferOpen)

	// 当前有开启状态的通道支持的代付方式
	types := []option{}
	if chans, err := h.a.Payout.TransferChannels(ctx); err == nil {
		seen := map[string]bool{}
		for _, c := range chans {
			if c.Status != model.StatusOn {
				continue
			}
			for _, t := range c.TransTypes {
				if !seen[t] && payout.ValidTransferType(t) {
					seen[t] = true
				}
			}
		}
		for _, t := range []string{payout.TransferAlipay, payout.TransferWxpay, payout.TransferQQ, payout.TransferBank} {
			if seen[t] {
				types = append(types, option{Value: t, Label: transferTypeLabels[t]})
			}
		}
	} else if _, ok := model.AsBizError(err); !ok {
		httpx.Fail(w, r, err)
		return
	}

	out := map[string]any{
		"transfer_open":    open,              // 平台总开关
		"transfer_enabled": m.TransferEnabled, // 商户是否已开通
		"available":        open && m.TransferEnabled && m.Status == model.MerchantNormal && len(types) > 0,
		"min_amount":       conf.GetAmount(ctx, sysconf.KeyTransferMinAmount),
		"max_amount":       conf.GetAmount(ctx, sysconf.KeyTransferMaxAmount), // 0 = 不限
		"pay_types":        types,
		"balance":          m.Balance,
		"has_password":     m.PasswordHash != "",
	}
	// 带 amount 时按当前生效的规则（系统设置 + 商户组覆盖）试算手续费
	amount, err := queryAmount(r, "amount")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if amount != nil && *amount > 0 {
		fee, err := h.a.Payout.TransferFee(ctx, m.ID, *amount)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		out["amount"], out["fee"], out["cost_amount"] = *amount, fee, *amount+fee
	}
	rate, feeMin := conf.GetBP(ctx, sysconf.KeyTransferRateBP), conf.GetAmount(ctx, sysconf.KeyTransferFeeMin)
	if g, err := store.GroupGet(ctx, h.a.Pool, m.GroupID); err == nil {
		if gs, err := payout.ParseGroupSettings(g.Settings); err == nil {
			if gs.TransferRateBP != nil {
				rate = *gs.TransferRateBP
			}
			if gs.TransferFeeMin != nil {
				feeMin = *gs.TransferFeeMin
			}
		}
	}
	out["rate_bp"], out["fee_min"] = rate, feeMin
	httpx.OK(w, out)
}

type transferReq struct {
	PayType  string       `json:"pay_type"`
	Account  string       `json:"account"`
	Name     string       `json:"name"`
	Amount   money.Amount `json:"amount"`
	Remark   string       `json:"remark"`
	OutBizNo string       `json:"out_biz_no"` // 可选的幂等键；不传由平台生成
	Password string       `json:"password"`
}

// transferCreate POST /transfers：发起代付（二次验证登录密码，写审计）。
// 开通状态、限额、余额与幂等由 payout.CreateTransfer 校验；这里先做便宜的参数检查，避免无谓地消耗二次验证次数。
func (h *handler) transferCreate(w http.ResponseWriter, r *http.Request) {
	var in transferReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ctx := r.Context()
	m := current(r)
	in.PayType, in.Account, in.Name = strings.TrimSpace(in.PayType), strings.TrimSpace(in.Account), strings.TrimSpace(in.Name)
	in.Remark, in.OutBizNo = strings.TrimSpace(in.Remark), strings.TrimSpace(in.OutBizNo)
	var v httpx.Validator
	v.Check(payout.ValidTransferType(in.PayType), "不支持的代付方式").
		Required("收款账号", in.Account).MaxLen("收款账号", in.Account, 128).
		MaxLen("收款人姓名", in.Name, 64).MaxLen("备注", in.Remark, 200).
		Check(in.Amount > 0 && in.Amount <= money.MaxAmount, "转账金额不正确").
		Check(in.OutBizNo == "" || validNo(in.OutBizNo), "转账单号格式不正确").
		Check(!strings.ContainsAny(in.Account+in.Name+in.Remark, "\r\n\t\x00"), "输入包含非法字符")
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !h.a.Conf.GetBool(ctx, sysconf.KeyTransferOpen) {
		httpx.Fail(w, r, model.Rejected("平台未开放代付功能"))
		return
	}
	if !m.TransferEnabled || m.Status != model.MerchantNormal {
		httpx.Fail(w, r, model.Rejected("该商户未开通代付功能"))
		return
	}
	if err := h.a.Account.Reauth(ctx, m.ID, in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.OutBizNo == "" {
		in.OutBizNo = "M" + h.a.IDGen.BizNo(ctx)
	}
	t, err := h.a.Payout.CreateTransfer(ctx, payout.TransferInput{
		MerchantID: m.ID, OutBizNo: in.OutBizNo, PayType: in.PayType, Account: in.Account, Name: in.Name,
		Amount: in.Amount, Remark: in.Remark, Source: model.TransferSourceMerchant,
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if t.MerchantID != m.ID {
		httpx.Fail(w, r, model.NotFound("代付单不存在"))
		return
	}
	h.a.Auth.Audit(r, "merchant.transfer.create", t.BizNo,
		map[string]any{"pay_type": t.PayType, "amount": t.Amount.String(), "cost_amount": t.CostAmount.String(), "status": t.Status})
	httpx.OK(w, toTransfer(t))
}

// transferList GET /transfers：代付记录。参数：biz_no、out_biz_no、pay_type、status、created_from、created_to。
func (h *handler) transferList(w http.ResponseWriter, r *http.Request) {
	mid := auth.MerchantID(r.Context())
	f := store.TransferFilter{MerchantID: &mid}
	var err error
	if f.BizNo, err = queryNo(r, "biz_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.OutBizNo, err = queryNo(r, "out_biz_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.PayType = httpx.QueryString(r, "pay_type"); f.PayType != "" && !payout.ValidTransferType(f.PayType) {
		httpx.Fail(w, r, model.BadRequest("参数 pay_type 不正确"))
		return
	}
	if f.Status, err = queryInt16(r, "status"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	tr, err := queryTimeRange(r, "created_from", "created_to")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = boundedRange(tr, h.a.Now(), f.BizNo != "" || f.OutBizNo != ""); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	items, total, err := store.TransferList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.Paged(w, toTransfers(items), total, p)
}

// transferDetail GET /transfers/{biz_no}。非本人代付单返回 404。
func (h *handler) transferDetail(w http.ResponseWriter, r *http.Request) {
	t, err := h.a.Account.TransferOf(r.Context(), auth.MerchantID(r.Context()), chi.URLParam(r, "biz_no"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, toTransfer(t))
}

// transferQuery POST /transfers/{biz_no}/query：向上游查询处理中的代付并返回最新状态。
func (h *handler) transferQuery(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mid := auth.MerchantID(ctx)
	// 先做归属校验（非本人一律 404），再交给 payout 同步上游
	own, err := h.a.Account.TransferOf(ctx, mid, chi.URLParam(r, "biz_no"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	t, err := h.a.Payout.QueryTransfer(ctx, mid, own.BizNo, "")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if t.MerchantID != mid {
		httpx.Fail(w, r, model.NotFound("代付单不存在"))
		return
	}
	httpx.OK(w, toTransfer(t))
}
