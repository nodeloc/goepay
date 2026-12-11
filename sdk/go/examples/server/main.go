// 最小的商户站点示例：下单 + 接收支付结果通知。只依赖标准库与本 SDK。
//
//	GOEPAY_BASE_URL=https://pay.example.com/ GOEPAY_PID=1000 \
//	GOEPAY_PRIVATE_KEY=<商户私钥 Base64> GOEPAY_PLATFORM_PUBLIC_KEY=<平台公钥 Base64> \
//	GOEPAY_KEY=<MD5 密钥，可选，仅 V1 接口需要> \
//	SHOP_LISTEN=127.0.0.1:8080 SHOP_PUBLIC_URL=https://shop.example.com \
//	go run ./examples/server
//
//	GET /create?api=v2&money=1.00   服务端下单，返回支付参数（JSON）；api=v1 走 mapi.php
//	GET /submit?api=v2&money=1.00   跳转到平台收银台（页面跳转支付）
//	GET /notify                     异步通知：验签 → 核对 → 幂等入账 → 输出 success
//	GET /return                     同步跳转：验签后展示结果（不作为发货依据）
//	GET /orders                     查看本示例内存里的订单
//
// 订单保存在内存里，重启即丢失——真实系统请换成数据库，并用事务或唯一约束保证「只发货一次」。
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	goepay "github.com/nodeloc/goepay/sdk/go"
)

type order struct {
	Money   string `json:"money"` // 金额始终是字符串
	API     string `json:"api"`
	Paid    bool   `json:"paid"`
	TradeNo string `json:"trade_no,omitempty"`
}

type shop struct {
	client    *goepay.Client
	publicURL string

	mu     sync.Mutex
	orders map[string]*order
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	listen := env("SHOP_LISTEN", "127.0.0.1:8080")
	client, err := goepay.New(goepay.Config{
		BaseURL:           env("GOEPAY_BASE_URL", "https://pay.example.com/"),
		PID:               env("GOEPAY_PID", "1000"),
		Key:               os.Getenv("GOEPAY_KEY"),
		PrivateKey:        os.Getenv("GOEPAY_PRIVATE_KEY"),
		PlatformPublicKey: os.Getenv("GOEPAY_PLATFORM_PUBLIC_KEY"),
	})
	if err != nil {
		log.Fatal(err)
	}
	s := &shop{client: client, publicURL: strings.TrimRight(env("SHOP_PUBLIC_URL", "http://"+listen), "/"), orders: map[string]*order{}}

	mux := http.NewServeMux()
	mux.HandleFunc("/create", s.create)
	mux.HandleFunc("/submit", s.submit)
	mux.HandleFunc("/notify", s.notify)
	mux.HandleFunc("/return", s.returned)
	mux.HandleFunc("/orders", s.list)
	srv := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("示例商户站点已启动：http://%s（对外地址 %s）", listen, s.publicURL)
	log.Fatal(srv.ListenAndServe())
}

func (s *shop) newOrder(r *http.Request) (string, goepay.Params) {
	api, money := "v2", "1.00"
	if r.URL.Query().Get("api") == "v1" {
		api = "v1"
	}
	if m := r.URL.Query().Get("money"); m != "" {
		money = m
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	outTradeNo := "DEMO" + time.Now().Format("20060102150405") + hex.EncodeToString(suffix)
	s.mu.Lock()
	s.orders[outTradeNo] = &order{Money: money, API: api}
	s.mu.Unlock()
	return api, goepay.Params{
		"type":         "alipay",
		"out_trade_no": outTradeNo,
		"notify_url":   s.publicURL + "/notify",
		"return_url":   s.publicURL + "/return",
		"name":         "示例商品",
		"money":        money,
	}
}

func (s *shop) fail(w http.ResponseWriter, err error) {
	var ae *goepay.APIError
	if errors.As(err, &ae) {
		http.Error(w, fmt.Sprintf("平台返回失败：%s（code=%d）", ae.Msg, ae.Code), http.StatusBadGateway)
		return
	}
	log.Print(err)
	http.Error(w, "内部错误", http.StatusInternalServerError)
}

func (s *shop) create(w http.ResponseWriter, r *http.Request) {
	api, p := s.newOrder(r)
	p["clientip"], _, _ = net.SplitHostPort(r.RemoteAddr)
	var (
		res goepay.Result
		err error
	)
	if api == "v1" {
		res, err = s.client.V1Create(r.Context(), p)
	} else {
		p["method"], p["device"] = "web", "pc"
		res, err = s.client.Create(r.Context(), p)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.mu.Lock()
	s.orders[p["out_trade_no"]].TradeNo = res.Str("trade_no")
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"out_trade_no": p["out_trade_no"], "result": res})
}

func (s *shop) submit(w http.ResponseWriter, r *http.Request) {
	api, p := s.newOrder(r)
	var (
		target string
		err    error
	)
	if api == "v1" {
		target, err = s.client.V1SubmitURL(p)
	} else {
		target, err = s.client.SubmitURL(p)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *shop) notify(w http.ResponseWriter, r *http.Request) {
	p := goepay.ParamsFromValues(r.URL.Query())
	// 1. 验签：传入收到的全部参数
	if !s.client.VerifyNotify(p) {
		http.Error(w, "fail", http.StatusBadRequest)
		return
	}
	// 2. 只有 TRADE_SUCCESS 表示支付成功
	if p["trade_status"] != "TRADE_SUCCESS" {
		fmt.Fprint(w, goepay.NotifySuccess)
		return
	}
	// 3. 核对订单与金额（字符串比较，不做浮点运算）
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.orders[p["out_trade_no"]]
	if o == nil || o.Money != p["money"] {
		http.Error(w, "fail", http.StatusBadRequest)
		return
	}
	// 4. 幂等：同一笔订单的通知可能到达多次
	if !o.Paid {
		o.Paid, o.TradeNo = true, p["trade_no"]
		log.Printf("订单 %s 已支付，平台订单号 %s", p["out_trade_no"], p["trade_no"])
	}
	// 5. 原样输出 success
	fmt.Fprint(w, goepay.NotifySuccess)
}

func (s *shop) returned(w http.ResponseWriter, r *http.Request) {
	p := goepay.ParamsFromValues(r.URL.Query())
	if !s.client.VerifyNotify(p) {
		http.Error(w, "验签失败", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	o := s.orders[p["out_trade_no"]]
	paid := o != nil && o.Paid
	s.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if paid {
		fmt.Fprint(w, "支付成功")
		return
	}
	fmt.Fprint(w, "支付结果确认中，请稍后刷新")
}

func (s *shop) list(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(s.orders)
}
