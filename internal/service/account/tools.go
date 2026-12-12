package account

import (
	"context"
	"encoding/base64"
	"regexp"
	"strings"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
)

// TestPayMaxAmount 是商户中心单笔测试支付的金额上限（测试支付只用于验证收款链路）。
const TestPayMaxAmount money.Amount = 100_00

var payTypeNameRe = regexp.MustCompile(`^[a-z0-9_.]{1,32}$`)

// ToolOrderInput 是测试支付 / 余额充值的下单入参。
type ToolOrderInput struct {
	Amount   money.Amount
	PayType  string // 支付方式调用值；空串 = 进入收银台由付款人选择
	ClientIP string
	Device   string // pc / mobile / wechat / alipay / qq
}

// ToolOrder 是测试支付 / 余额充值的下单结果：把浏览器带到 PayURL 即可付款。
type ToolOrder struct {
	TradeNo string       `json:"trade_no"`
	Amount  money.Amount `json:"amount"`
	PayURL  string       `json:"pay_url"`
}

func (s *Service) activeMerchant(ctx context.Context, merchantID int64) (*model.Merchant, error) {
	m, err := s.getMerchant(ctx, merchantID)
	if err != nil {
		return nil, err
	}
	switch m.Status {
	case model.MerchantNormal:
		return m, nil
	case model.MerchantPending:
		return nil, model.Forbidden("账号正在审核中，审核通过后才能使用该功能")
	}
	return nil, errBanned
}

func checkPayType(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name != "" && !payTypeNameRe.MatchString(name) {
		return "", model.BadRequest("支付方式无效")
	}
	return name, nil
}

// TestPay 创建一笔测试支付订单（BizTest）并返回买家支付页地址。
//
// 受系统设置 test_pay_open 控制；金额 0.01 ~ 100.00 元。收款商户：系统配置了 test_pay_merchant_id 时计入该商户
// （与首页的测试支付一致），未配置时计入当前商户自己（可在订单列表里看到，并按正常费率入账）。
func (s *Service) TestPay(ctx context.Context, merchantID int64, in ToolOrderInput) (*ToolOrder, error) {
	if !s.d.Conf.GetBool(ctx, sysconf.KeyTestPayOpen) {
		return nil, model.Rejected("系统未开放测试支付")
	}
	if _, err := s.activeMerchant(ctx, merchantID); err != nil {
		return nil, err
	}
	if in.Amount <= 0 {
		return nil, model.BadRequest("请输入测试金额")
	}
	if in.Amount > TestPayMaxAmount {
		return nil, model.BadRequest("测试支付金额不能超过 %s 元", TestPayMaxAmount)
	}
	payType, err := checkPayType(in.PayType)
	if err != nil {
		return nil, err
	}
	payee := merchantID
	if id := s.d.Conf.GetInt(ctx, sysconf.KeyTestPayMerchantID); id > 0 {
		payee = id
	}
	o, err := s.d.Trade.CreateOrder(ctx, trade.CreateOrderInput{
		MerchantID:  payee,
		BizType:     model.BizTest,
		PayType:     payType,
		OutTradeNo:  "TEST" + s.d.IDGen.TradeNo(ctx),
		Name:        "测试支付",
		Amount:      in.Amount,
		SignVersion: model.SignV1,
		ClientIP:    in.ClientIP,
		Device:      in.Device,
		Ext:         map[string]any{"from_merchant": merchantID, "source": "merchant_center"},
	})
	if err != nil {
		return nil, err
	}
	return &ToolOrder{TradeNo: o.TradeNo, Amount: o.Amount, PayURL: s.d.Trade.PageURL(ctx, trade.PageSubmit, o.TradeNo)}, nil
}

// RechargeLimits 返回余额充值的开关与金额范围（Max 为 0 表示不限）。
func (s *Service) RechargeLimits(ctx context.Context) (open bool, min, max money.Amount) {
	c := s.d.Conf
	return c.GetBool(ctx, sysconf.KeyRechargeOpen), c.GetAmount(ctx, sysconf.KeyRechargeMinAmount), c.GetAmount(ctx, sysconf.KeyRechargeMaxAmount)
}

// Recharge 创建一笔余额充值订单（BizRecharge）并返回支付页地址；支付成功后由交易核心记「余额充值」入账。
// 受系统设置 recharge_open 与金额范围控制。
func (s *Service) Recharge(ctx context.Context, merchantID int64, in ToolOrderInput) (*ToolOrder, error) {
	open, minAmt, maxAmt := s.RechargeLimits(ctx)
	if !open {
		return nil, model.Rejected("系统未开放余额充值")
	}
	if _, err := s.activeMerchant(ctx, merchantID); err != nil {
		return nil, err
	}
	if in.Amount <= 0 {
		return nil, model.BadRequest("请输入充值金额")
	}
	if minAmt > 0 && in.Amount < minAmt {
		return nil, model.BadRequest("单笔充值金额不能低于 %s 元", minAmt)
	}
	if maxAmt > 0 && in.Amount > maxAmt {
		return nil, model.BadRequest("单笔充值金额不能超过 %s 元", maxAmt)
	}
	payType, err := checkPayType(in.PayType)
	if err != nil {
		return nil, err
	}
	o, err := s.d.Trade.CreateOrder(ctx, trade.CreateOrderInput{
		MerchantID:  merchantID,
		BizType:     model.BizRecharge,
		PayType:     payType,
		OutTradeNo:  "RC" + s.d.IDGen.TradeNo(ctx),
		Name:        "余额充值",
		Amount:      in.Amount,
		SignVersion: model.SignV1,
		ClientIP:    in.ClientIP,
		Device:      in.Device,
		Ext:         map[string]any{"source": "merchant_center"},
	})
	if err != nil {
		return nil, err
	}
	return &ToolOrder{TradeNo: o.TradeNo, Amount: o.Amount, PayURL: s.d.Trade.PageURL(ctx, trade.PageSubmit, o.TradeNo)}, nil
}

// PayCodeURL 返回商户的固定收款码页面地址。
func (s *Service) PayCodeURL(ctx context.Context, merchantID int64) (string, error) {
	if _, err := s.activeMerchant(ctx, merchantID); err != nil {
		return "", err
	}
	return s.d.Trade.PayCodeURL(ctx, merchantID), nil
}

// QRCodePNG 把内容编码成二维码 PNG（size 为边长像素，限制在 120~1024）。
func QRCodePNG(content string, size int) ([]byte, error) {
	if content == "" || len(content) > 1024 {
		return nil, model.BadRequest("二维码内容无效")
	}
	size = min(max(size, 120), 1024)
	return qrcode.Encode(content, qrcode.Medium, size)
}

// QRCodeDataURL 返回可直接放进 <img src> 的 data URL。
func QRCodeDataURL(content string, size int) (string, error) {
	png, err := QRCodePNG(content, size)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}
