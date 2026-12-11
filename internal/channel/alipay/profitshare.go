package alipay

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

// 支付宝分账（alipay.trade.royalty.relation.* / alipay.trade.order.settle）。
//
// 整体流程：下单时带 extend_params.royalty_freeze=true 冻结资金 → 绑定分账接收方 →
// alipay.trade.order.settle 分账 → 需要退款时先回退分账 → 分完或不再分时完结（解冻剩余资金）。
//
// 本文件的接口只经过模拟网关测试，未经真实环境验证；不确定之处在各方法注释中单独标出。

// syncShareLimit 是同步分账一次最多携带的接收方数量，超过后改用异步模式。
const syncShareLimit = 3

// maxShareReceivers 是单次分账请求的接收方上限。
const maxShareReceivers = 20

// receiverType 把统一的接收方类型换成支付宝的账号类型。
func receiverType(t string) (string, error) {
	switch t {
	case channel.PSAlipayUserID:
		return "userId", nil
	case channel.PSAlipayLoginName:
		return "loginName", nil
	}
	return "", channel.NewError("", "支付宝分账只支持支付宝用户号或支付宝登录号作为接收方")
}

// definite 只把上游明确拒绝的错误转成可展示的业务错误；系统异常、超时等结果未知的错误原样返回。
func definite(prefix string, err error) error {
	var ae *apiError
	if errors.As(err, &ae) && !ae.unknownOutcome() {
		return channel.NewError(ae.code(), prefix+ae.text())
	}
	return err
}

// relation 绑定 / 解绑分账关系。
//
// out_request_no 只是该次操作的流水号，不能用固定值：解绑后再次绑定时若复用旧流水号，
// 上游可能按重复请求直接返回旧结果。绑定同一个接收方本身是幂等的。
func (p *Plugin) relation(ctx context.Context, ch *channel.Channel, method string, r channel.PSReceiver, withName bool) error {
	typ, err := receiverType(r.Type)
	if err != nil {
		return err
	}
	if r.Account == "" {
		return channel.NewError("", "分账接收方账号不能为空")
	}
	if withName && typ == "loginName" && r.Name == "" {
		return channel.NewError("", "以支付宝登录号添加分账接收方时必须填写账户实名")
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return err
	}
	receiver := map[string]string{"type": typ, "account": r.Account}
	if withName && r.Name != "" {
		receiver["name"] = r.Name
	}
	biz := map[string]any{
		"receiver_list":  []map[string]string{receiver},
		"out_request_no": p.deps.Now().In(chutil.Beijing).Format("20060102150405") + chutil.NewNonce(nil)()[:12],
	}
	resp, err := p.execute(ctx, c, method, biz, nil)
	if err != nil {
		return definite("", err)
	}
	// result_code 为 FAIL 时接口本身仍返回 10000。
	if resp.str("result_code") == "FAIL" {
		return channel.NewError("", "支付宝未受理该分账关系变更")
	}
	return nil
}

// AddReceiver 绑定分账接收方（alipay.trade.royalty.relation.bind）。
func (p *Plugin) AddReceiver(ctx context.Context, ch *channel.Channel, r channel.PSReceiver) error {
	return p.relation(ctx, ch, "alipay.trade.royalty.relation.bind", r, true)
}

// DeleteReceiver 解绑分账接收方（alipay.trade.royalty.relation.unbind）。
func (p *Plugin) DeleteReceiver(ctx context.Context, ch *channel.Channel, r channel.PSReceiver) error {
	return p.relation(ctx, ch, "alipay.trade.royalty.relation.unbind", r, false)
}

// ProfitShare 请求分账（alipay.trade.order.settle），以 out_request_no=ShareNo 幂等。
//
// 接收方不超过 3 个时使用同步模式（royalty_mode=sync）：接口成功即分账完成，直接返回成功；
// 超过时使用异步模式，返回处理中，由 ProfitShareQuery 取得各接收方的结果。
// 「同步模式下接口成功即全部到账」依据接口文档的描述，未经真实环境验证；
// 对账要求严格的调用方可以在成功后再查询一次明细。
func (p *Plugin) ProfitShare(ctx context.Context, req *channel.ProfitShareRequest) (*channel.ProfitShareResult, error) {
	if req == nil || req.Order == nil || req.ShareNo == "" {
		return nil, channel.NewError("", "分账请求不完整")
	}
	if req.Order.APITradeNo == "" {
		return nil, channel.NewError("", "分账需要支付宝交易号")
	}
	if len(req.Receivers) == 0 {
		return nil, channel.NewError("", "分账接收方不能为空")
	}
	if len(req.Receivers) > maxShareReceivers {
		return nil, channel.NewError("", "单次分账的接收方数量超过上限")
	}
	params := make([]map[string]string, 0, len(req.Receivers))
	results := make([]channel.PSShareResult, 0, len(req.Receivers))
	for _, r := range req.Receivers {
		typ, err := receiverType(r.Receiver.Type)
		if err != nil {
			return nil, err
		}
		if r.Receiver.Account == "" {
			return nil, channel.NewError("", "分账接收方账号不能为空")
		}
		if r.Amount <= 0 {
			return nil, channel.NewError("", "分账金额必须大于 0")
		}
		params = append(params, map[string]string{
			"royalty_type":  "transfer",
			"trans_in_type": typ,
			"trans_in":      r.Receiver.Account,
			"amount":        r.Amount.String(),
			"desc":          chutil.FirstNonEmpty(r.Desc, "订单分账"),
		})
		results = append(results, channel.PSShareResult{Account: r.Receiver.Account, Amount: r.Amount, Status: channel.StatusSuccess})
	}
	c, err := loadConfig(req.Channel, true)
	if err != nil {
		return nil, err
	}
	sync := len(params) <= syncShareLimit
	biz := map[string]any{
		"out_request_no":     req.ShareNo,
		"trade_no":           req.Order.APITradeNo,
		"royalty_parameters": params,
		"royalty_mode":       "async",
	}
	if sync {
		biz["royalty_mode"] = "sync"
	}
	if req.Finish {
		biz["extend_params"] = map[string]string{"royalty_finish": "true"}
	}
	resp, err := p.execute(ctx, c, "alipay.trade.order.settle", biz, nil)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && !ae.unknownOutcome() {
			return &channel.ProfitShareResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	res := &channel.ProfitShareResult{Status: channel.StatusProcessing, APIShareNo: resp.str("settle_no")}
	if sync {
		res.Status = channel.StatusSuccess
		res.Receivers = results
	}
	return res, nil
}

// royaltyDetail 是分账查询返回的一条明细。
type royaltyDetail struct {
	OperationType string `json:"operation_type"`
	TransIn       string `json:"trans_in"`
	Amount        string `json:"amount"`
	State         string `json:"state"`
	ErrorCode     string `json:"error_code"`
	ErrorDesc     string `json:"error_desc"`
}

// ProfitShareQuery 查询分账结果（alipay.trade.order.settle.query）。
// 有上游分账单号时用 settle_no 查询，否则用 out_request_no + trade_no。
//
// 上游明确报错（例如分账请求从未到达、查无此单）时返回处理中并带上原因：
// 此时用原 ShareNo 重新调用 ProfitShare 是安全的（幂等），由它给出最终结论。
func (p *Plugin) ProfitShareQuery(ctx context.Context, req *channel.ProfitShareRequest) (*channel.ProfitShareResult, error) {
	if req == nil || req.Order == nil {
		return nil, channel.NewError("", "分账查询请求不完整")
	}
	biz := map[string]any{}
	switch {
	case req.APIShareNo != "":
		biz["settle_no"] = req.APIShareNo
	case req.ShareNo != "" && req.Order.APITradeNo != "":
		biz["out_request_no"] = req.ShareNo
		biz["trade_no"] = req.Order.APITradeNo
	default:
		return nil, channel.NewError("", "分账查询需要支付宝分账单号，或平台分账单号与支付宝交易号")
	}
	c, err := loadConfig(req.Channel, true)
	if err != nil {
		return nil, err
	}
	resp, err := p.execute(ctx, c, "alipay.trade.order.settle.query", biz, nil)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && !ae.unknownOutcome() {
			return &channel.ProfitShareResult{Status: channel.StatusProcessing, APIShareNo: req.APIShareNo, Msg: "支付宝分账查询失败：" + ae.Error()}, nil
		}
		return nil, err
	}
	var details []royaltyDetail
	if raw, ok := resp["royalty_detail_list"]; ok {
		if err := json.Unmarshal(raw, &details); err != nil {
			return nil, &chutil.NetError{Err: errors.New("支付宝返回的分账明细格式不正确")}
		}
	}
	res := &channel.ProfitShareResult{APIShareNo: req.APIShareNo}
	var pending, failed int
	for _, d := range details {
		// 只统计「分账」明细；补差、退分账等其它操作类型不属于本次分账的接收方结果。
		if d.OperationType != "" && d.OperationType != "transfer" {
			continue
		}
		item := channel.PSShareResult{Account: d.TransIn}
		if amt, err := money.Parse(d.Amount); err == nil {
			item.Amount = amt
		}
		switch d.State {
		case "SUCCESS":
			item.Status = channel.StatusSuccess
		case "FAIL":
			item.Status = channel.StatusFailed
			item.Msg = "[" + d.ErrorCode + "]" + d.ErrorDesc
			if res.Msg == "" {
				res.Msg = item.Msg
			}
			failed++
		case "PROCESSING":
			item.Status = channel.StatusProcessing
			pending++
		default:
			return nil, &chutil.NetError{Err: errors.New("支付宝返回了无法识别的分账状态")}
		}
		res.Receivers = append(res.Receivers, item)
	}
	switch {
	case len(res.Receivers) == 0:
		return nil, &chutil.NetError{Err: errors.New("支付宝未返回分账明细")}
	case pending > 0:
		res.Status = channel.StatusProcessing
	case failed == len(res.Receivers):
		res.Status = channel.StatusFailed
	default:
		res.Status = channel.StatusSuccess
	}
	return res, nil
}

// ProfitShareReturn 分账回退：通过退款接口（alipay.trade.refund）携带 refund_royalty_parameters、
// 退款金额为 0，把已分给接收方的资金退回分账方，以 out_request_no=ReturnNo 幂等。
//
// 这是在没有独立「退分账」接口的前提下采用的做法，未经真实环境验证：
// 接口成功即视为回退成功。分给个人账户的资金通常不支持回退，接收方还需要开启分账回退授权。
func (p *Plugin) ProfitShareReturn(ctx context.Context, req *channel.ProfitShareReturnRequest) (*channel.ProfitShareResult, error) {
	if req == nil || req.Order == nil || req.ReturnNo == "" {
		return nil, channel.NewError("", "分账回退请求不完整")
	}
	if req.Order.APITradeNo == "" {
		return nil, channel.NewError("", "分账回退需要支付宝交易号")
	}
	if req.Amount <= 0 {
		return nil, channel.NewError("", "回退金额必须大于 0")
	}
	typ, err := receiverType(req.Receiver.Type)
	if err != nil {
		return nil, err
	}
	if req.Receiver.Account == "" {
		return nil, channel.NewError("", "分账接收方账号不能为空")
	}
	c, err := loadConfig(req.Channel, true)
	if err != nil {
		return nil, err
	}
	biz := map[string]any{
		"trade_no":       req.Order.APITradeNo,
		"refund_amount":  "0",
		"out_request_no": req.ReturnNo,
		"refund_reason":  chutil.FirstNonEmpty(req.Desc, "分账回退"),
		"refund_royalty_parameters": []map[string]string{{
			"royalty_type":   "transfer",
			"trans_out_type": typ,
			"trans_out":      req.Receiver.Account,
			"amount":         req.Amount.String(),
		}},
	}
	if _, err := p.execute(ctx, c, "alipay.trade.refund", biz, nil); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && !ae.unknownOutcome() {
			return &channel.ProfitShareResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	return &channel.ProfitShareResult{
		Status:    channel.StatusSuccess,
		Receivers: []channel.PSShareResult{{Account: req.Receiver.Account, Amount: req.Amount, Status: channel.StatusSuccess}},
	}, nil
}

// ProfitShareFinish 完结分账：发起一笔不带接收方、只带 royalty_finish=true 的分账请求，解冻剩余资金。
func (p *Plugin) ProfitShareFinish(ctx context.Context, ch *channel.Channel, o *channel.Order, shareNo string) error {
	if o == nil || shareNo == "" {
		return channel.NewError("", "完结分账请求不完整")
	}
	if o.APITradeNo == "" {
		return channel.NewError("", "完结分账需要支付宝交易号")
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return err
	}
	biz := map[string]any{
		"out_request_no": shareNo,
		"trade_no":       o.APITradeNo,
		"extend_params":  map[string]string{"royalty_finish": "true"},
	}
	if _, err := p.execute(ctx, c, "alipay.trade.order.settle", biz, nil); err != nil {
		return definite("支付宝完结分账失败：", err)
	}
	return nil
}
