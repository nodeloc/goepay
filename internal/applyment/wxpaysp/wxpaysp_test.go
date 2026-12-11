package wxpaysp_test

import (
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/applyment/wxpaysp"
	"github.com/nodeloc/goepay/internal/channel"
)

// 以下全部为虚构的测试数据。
const (
	testAPIKey   = "0123456789abcdef0123456789abcdef"
	testAppID    = "wx0000000000000001"
	testMchID    = "1900000001"
	testSerialNo = "3775B6A45ACD588826D15E583A95F5DD00000001"
	testPubKeyID = "PUB_KEY_ID_0100000000000000000000000000000001"
)

var fixedNow = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)

var (
	keyOnce sync.Once
	mchKey  *rsa.PrivateKey // 服务商商户 API 私钥
	wxKey   *rsa.PrivateKey // 「微信支付公钥」对应的私钥（只在模拟上游里使用）
	evilKey *rsa.PrivateKey // 伪造者
)

func keys(tb testing.TB) {
	tb.Helper()
	keyOnce.Do(func() {
		gen := func() *rsa.PrivateKey {
			k, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				panic(err)
			}
			return k
		}
		mchKey, wxKey, evilKey = gen(), gen(), gen()
	})
}

func privPEM(k *rsa.PrivateKey) string {
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func pubPEM(k *rsa.PublicKey) string {
	der, _ := x509.MarshalPKIXPublicKey(k)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func rawSign(k *rsa.PrivateKey, parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\n") + "\n"))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, h[:])
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func rawVerify(k *rsa.PublicKey, sig string, parts ...string) bool {
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	h := sha256.Sum256([]byte(strings.Join(parts, "\n") + "\n"))
	return rsa.VerifyPKCS1v15(k, crypto.SHA256, h[:], raw) == nil
}

func oaepOpen(tb testing.TB, k *rsa.PrivateKey, ct string) string {
	tb.Helper()
	raw, err := base64.StdEncoding.DecodeString(ct)
	if err != nil {
		tb.Fatalf("密文不是 base64：%v", err)
	}
	plain, err := rsa.DecryptOAEP(sha1.New(), nil, k, raw, nil)
	if err != nil {
		tb.Fatalf("OAEP 解密失败：%v", err)
	}
	return string(plain)
}

func oaepSeal(k *rsa.PublicKey, plain string) string {
	ct, err := rsa.EncryptOAEP(sha1.New(), rand.Reader, k, []byte(plain), nil)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(ct)
}

func gcmSeal(key, nonce, aad string, plain []byte) string {
	block, _ := aes.NewCipher([]byte(key))
	gcm, _ := cipher.NewGCM(block)
	return base64.StdEncoding.EncodeToString(gcm.Seal(nil, []byte(nonce), plain, []byte(aad)))
}

// ---------------------------------------------------------------- 模拟上游

type call struct {
	Method, Path string
	Header       http.Header
	Body         map[string]any
	Meta         map[string]string // 图片上传的 meta
	File         []byte
}

type wxServer struct {
	t        testing.TB
	srv      *httptest.Server
	mu       sync.Mutex
	calls    []call
	handlers map[string]func(c call) (int, any)
	badSign  bool
}

var authRe = regexp.MustCompile(`^WECHATPAY2-SHA256-RSA2048 mchid="([^"]*)",nonce_str="([^"]*)",signature="([^"]*)",timestamp="([^"]*)",serial_no="([^"]*)"$`)

func newServer(t testing.TB) *wxServer {
	keys(t)
	s := &wxServer{t: t, handlers: map[string]func(call) (int, any){}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *wxServer) on(key string, h func(c call) (int, any)) { s.handlers[key] = h }

func (s *wxServer) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	c := call{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone()}
	signed := string(raw)
	if mt, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		// 图片上传：签名串里的请求体是 meta 的 JSON 文本
		mr := multipart.NewReader(strings.NewReader(string(raw)), params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(p)
			switch p.FormName() {
			case "meta":
				signed = string(b)
				_ = json.Unmarshal(b, &c.Meta)
			case "file":
				c.File = b
			}
		}
	} else if len(raw) > 0 {
		if err := json.Unmarshal(raw, &c.Body); err != nil {
			s.t.Errorf("请求体不是 JSON：%v", err)
		}
	}
	m := authRe.FindStringSubmatch(r.Header.Get("Authorization"))
	if m == nil || m[1] != testMchID || m[5] != testSerialNo || m[4] != strconv.FormatInt(fixedNow.Unix(), 10) ||
		!rawVerify(&mchKey.PublicKey, m[3], r.Method, r.URL.RequestURI(), m[4], m[2], signed) {
		s.t.Errorf("请求签名无效：%s %s", r.Method, r.URL.RequestURI())
		s.reply(w, http.StatusUnauthorized, `{"code":"SIGN_ERROR","message":"签名错误"}`)
		return
	}
	s.mu.Lock()
	s.calls = append(s.calls, c)
	h := s.handlers[c.Method+" "+c.Path]
	s.mu.Unlock()
	if h == nil {
		s.reply(w, http.StatusNotFound, `{"code":"RESOURCE_NOT_EXISTS","message":"记录不存在"}`)
		return
	}
	status, body := h(c)
	switch b := body.(type) {
	case nil:
		s.reply(w, status, "")
	case string:
		s.reply(w, status, b)
	default:
		js, _ := json.Marshal(b)
		s.reply(w, status, string(js))
	}
}

func (s *wxServer) reply(w http.ResponseWriter, status int, body string) {
	ts := strconv.FormatInt(fixedNow.Unix(), 10)
	signed := body
	if s.badSign {
		signed += " "
	}
	w.Header().Set("Wechatpay-Timestamp", ts)
	w.Header().Set("Wechatpay-Nonce", "srvnonce0123456789")
	w.Header().Set("Wechatpay-Serial", testPubKeyID)
	w.Header().Set("Wechatpay-Signature", rawSign(wxKey, ts, "srvnonce0123456789", signed))
	if body != "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (s *wxServer) count(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c.Method+" "+c.Path == key {
			n++
		}
	}
	return n
}

func (s *wxServer) last(key string) call {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.calls) - 1; i >= 0; i-- {
		if s.calls[i].Method+" "+s.calls[i].Path == key {
			return s.calls[i]
		}
	}
	s.t.Fatalf("没有收到 %s", key)
	return call{}
}

// ---------------------------------------------------------------- 夹具

func newPlugin() *wxpaysp.Plugin {
	return wxpaysp.New(channel.Deps{
		HTTP:   &http.Client{Timeout: 5 * time.Second},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return fixedNow },
	}, nil)
}

func newEnv(s *wxServer) *applyment.Env {
	return &applyment.Env{
		ApplyChannelID: 7,
		Config: map[string]string{
			"settlement_id_individual": "719", "settlement_id_enterprise": "716", "qualification_type": "零售批发",
		},
		Channel: &channel.Channel{ID: 3, Plugin: "wxpayn", PayType: "wxpay", Config: map[string]string{
			"appid": testAppID, "appmchid": testMchID, "apiv3_key": testAPIKey, "mch_serial_no": testSerialNo,
			"mch_private_key":         privPEM(mchKey),
			"wechatpay_public_key_id": testPubKeyID, "wechatpay_public_key": pubPEM(&wxKey.PublicKey),
			"api_base": s.srv.URL,
		}},
		NotifyURL: "https://pay.example.com/applyment/notify/7",
		SiteURL:   "https://pay.example.com/",
	}
}

// memFiles 是内存里的进件材料。
type memFiles struct {
	mu       sync.Mutex
	files    map[string]*applyment.File
	upstream map[string]string
}

func (m *memFiles) Get(_ context.Context, id string) (*applyment.File, error) {
	f, ok := m.files[id]
	if !ok {
		return nil, errors.New("not found")
	}
	return f, nil
}

func (m *memFiles) SetUpstream(_ context.Context, id, up string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.upstream[id] = up
	return nil
}

var jpeg = []byte{0xFF, 0xD8, 0xFF, 0xE0, 'f', 'a', 'k', 'e'}

func newFiles() *memFiles {
	f := &memFiles{files: map[string]*applyment.File{}, upstream: map[string]string{}}
	for _, id := range []string{"11", "12", "13", "14", "15"} {
		f.files[id] = &applyment.File{ID: id, Name: "photo" + id + ".jpg", Mime: "image/jpeg", Data: append(append([]byte{}, jpeg...), id...)}
	}
	f.files["99"] = &applyment.File{ID: "99", Name: "doc.pdf", Mime: "application/pdf", Data: []byte("%PDF-1.4")}
	return f
}

// enterpriseInfo 是一份完整的企业进件资料（虚构）。
func enterpriseInfo() map[string]any {
	return map[string]any{
		"license_copy": "11", "license_number": "91440300MA5EXAMPLE", "merchant_name": "示例科技有限公司",
		"legal_person": "张三", "license_address": "示例市示例区示例路 1 号",
		"license_period": map[string]any{"begin": "2020-01-01", "end": "长期"},
		"id_card_copy":   "12", "id_card_national": "13", "id_card_name": "张三", "id_card_number": "110101199001011234",
		"id_card_address": "示例市示例路 2 号", "id_card_period": map[string]any{"begin": "2019-01-01", "end": "2039-01-01"},
		"merchant_shortname": "示例科技", "service_phone": "0755-00000000",
		"sales_scenes_type": []any{"SALES_SCENES_STORE", "SALES_SCENES_WEB"},
		"biz_store_name":    "示例门店", "biz_store_region": map[string]any{"codes": []any{"440000", "440300"}, "names": []any{"广东省", "深圳市"}},
		"biz_store_address": "示例路 3 号", "store_entrance_pic": []any{"14"}, "indoor_pic": []any{"14", "15"},
		"domain":            "shop.example.com",
		"bank_account_type": "BANK_ACCOUNT_TYPE_CORPORATE", "account_name": "示例科技有限公司",
		"account_bank": map[string]any{"value": "1000009561", "label": "招商银行",
			"extra": map[string]any{"account_bank": "招商银行", "need_bank_branch": "true"}},
		"bank_region":    map[string]any{"codes": []any{"440000", "440300"}, "names": []any{"广东省", "深圳市"}},
		"bank_branch":    map[string]any{"value": "308584000013", "label": "招商银行深圳示例支行"},
		"account_number": "6225880000000000", "contact_type": "LEGAL",
		"mobile_phone": "13800000000", "contact_email": "owner@example.com",
	}
}

func app(info map[string]any) *applyment.Application {
	return &applyment.Application{MerchantID: 1000, ApplyNo: "AP2026121100000001", MchType: wxpaysp.SubjectEnterprise, Info: info}
}

// ---------------------------------------------------------------- 提交

func TestSubmitBuildsEncryptedRequest(t *testing.T) {
	s := newServer(t)
	media := 0
	s.on("POST /v3/merchant/media/upload", func(c call) (int, any) {
		media++
		sum := sha256.Sum256(c.File)
		if c.Meta["sha256"] != strings.ToLower(strings.TrimSpace(hexOf(sum[:]))) {
			t.Errorf("meta.sha256 与文件内容不符")
		}
		return 200, map[string]string{"media_id": "MEDIA-" + strconv.Itoa(media)}
	})
	s.on("POST /v3/applyment4sub/applyment/", func(c call) (int, any) {
		return 200, `{"applyment_id":2000002124775691}`
	})
	files := newFiles()
	res, err := newPlugin().Submit(context.Background(), &applyment.SubmitRequest{Env: newEnv(s), App: app(enterpriseInfo()), Files: files})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != 1 || res.ThirdID != "2000002124775691" {
		t.Fatalf("结果不对：%+v", res)
	}
	// 同一张图片只上传一次：11 12 13 14 15 共 5 张
	if n := s.count("POST /v3/merchant/media/upload"); n != 5 {
		t.Fatalf("图片应上传 5 次（去重），实际 %d", n)
	}
	if len(files.upstream) != 5 {
		t.Fatalf("应记录上游 media_id：%v", files.upstream)
	}
	c := s.last("POST /v3/applyment4sub/applyment/")
	if c.Header.Get("Wechatpay-Serial") != testPubKeyID {
		t.Fatalf("含加密字段时必须声明 Wechatpay-Serial，得到 %q", c.Header.Get("Wechatpay-Serial"))
	}
	b := c.Body
	if b["business_code"] != "AP2026121100000001" {
		t.Fatalf("business_code 应为平台申请单号：%v", b["business_code"])
	}
	subject := b["subject_info"].(map[string]any)
	if subject["subject_type"] != wxpaysp.SubjectEnterprise {
		t.Fatalf("subject_type 不对")
	}
	idCard := subject["identity_info"].(map[string]any)["id_card_info"].(map[string]any)
	if v, _ := idCard["id_card_number"].(string); v == "110101199001011234" || oaepOpen(t, wxKey, v) != "110101199001011234" {
		t.Fatalf("身份证号必须以微信支付公钥加密")
	}
	if oaepOpen(t, wxKey, idCard["id_card_name"].(string)) != "张三" || idCard["card_period_end"] != "2039-01-01" {
		t.Fatalf("身份证信息不对：%v", idCard)
	}
	lic := subject["business_license_info"].(map[string]any)
	if lic["period_end"] != "长期" || !strings.HasPrefix(lic["license_copy"].(string), "MEDIA-") {
		t.Fatalf("营业执照信息不对：%v", lic)
	}
	bank := b["bank_account_info"].(map[string]any)
	if oaepOpen(t, wxKey, bank["account_number"].(string)) != "6225880000000000" || bank["account_bank"] != "招商银行" ||
		bank["bank_address_code"] != "440300" || bank["bank_branch_id"] != "308584000013" {
		t.Fatalf("结算账户不对：%v", bank)
	}
	contact := b["contact_info"].(map[string]any)
	if contact["contact_type"] != "LEGAL" || oaepOpen(t, wxKey, contact["contact_name"].(string)) != "张三" ||
		oaepOpen(t, wxKey, contact["mobile_phone"].(string)) != "13800000000" {
		t.Fatalf("超级管理员信息不对：%v", contact)
	}
	sales := b["business_info"].(map[string]any)["sales_info"].(map[string]any)
	store := sales["biz_store_info"].(map[string]any)
	if store["biz_address_code"] != "440300" || len(store["indoor_pic"].([]any)) != 2 {
		t.Fatalf("门店信息不对：%v", store)
	}
	if sales["web_info"].(map[string]any)["domain"] != "shop.example.com" {
		t.Fatalf("网站信息不对")
	}
	st := b["settlement_info"].(map[string]any)
	if st["settlement_id"] != "716" || st["qualification_type"] != "零售批发" {
		t.Fatalf("结算规则不对：%v", st)
	}
	// 报文里不应出现任何明文敏感信息
	raw, _ := json.Marshal(b)
	for _, plain := range []string{"110101199001011234", "6225880000000000", "13800000000", "owner@example.com"} {
		if strings.Contains(string(raw), plain) {
			t.Fatalf("请求体含明文敏感信息 %s", plain)
		}
	}
}

func hexOf(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&0xf])
	}
	return string(out)
}

func TestSubmitTriState(t *testing.T) {
	upload := func(c call) (int, any) { return 200, map[string]string{"media_id": "M"} }
	cases := []struct {
		name       string
		status     int
		body       string
		badSign    bool
		wantDefine bool
	}{
		{"参数错误：明确拒绝", 400, `{"code":"PARAM_ERROR","message":"营业执照号码有误"}`, false, true},
		{"5xx：结果未知", 500, `{"code":"SYSTEM_ERROR","message":"系统错误"}`, false, false},
		{"频率限制：结果未知", 429, `{"code":"FREQUENCY_LIMITED","message":"频率超限"}`, false, false},
		{"应答验签失败：结果未知", 200, `{"applyment_id":1}`, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t)
			s.on("POST /v3/merchant/media/upload", upload)
			s.on("POST /v3/applyment4sub/applyment/", func(call) (int, any) {
				s.badSign = tc.badSign
				return tc.status, tc.body
			})
			_, err := newPlugin().Submit(context.Background(), &applyment.SubmitRequest{Env: newEnv(s), App: app(enterpriseInfo()), Files: newFiles()})
			if err == nil {
				t.Fatal("应当失败")
			}
			var ce *channel.Error
			if got := errors.As(err, &ce); got != tc.wantDefine {
				t.Fatalf("明确失败应为 %v，得到 %v（%v）", tc.wantDefine, got, err)
			}
		})
	}
}

func TestSubmitPreparationErrorsAreNotSent(t *testing.T) {
	s := newServer(t)
	s.on("POST /v3/merchant/media/upload", func(call) (int, any) {
		return 400, `{"code":"PARAM_ERROR","message":"图片格式不正确"}`
	})
	// 1. 渠道没配结算规则
	env := newEnv(s)
	delete(env.Config, "settlement_id_enterprise")
	_, err := newPlugin().Submit(context.Background(), &applyment.SubmitRequest{Env: env, App: app(enterpriseInfo()), Files: newFiles()})
	var ce *channel.Error
	if !errors.As(err, &ce) {
		t.Fatalf("缺少配置应是明确失败：%v", err)
	}
	// 2. 材料是 pdf
	info := enterpriseInfo()
	info["license_copy"] = "99"
	if _, err = newPlugin().Submit(context.Background(), &applyment.SubmitRequest{Env: newEnv(s), App: app(info), Files: newFiles()}); !errors.As(err, &ce) {
		t.Fatalf("pdf 材料应是明确失败：%v", err)
	}
	// 3. 图片上传被拒
	if _, err = newPlugin().Submit(context.Background(), &applyment.SubmitRequest{Env: newEnv(s), App: app(enterpriseInfo()), Files: newFiles()}); !errors.As(err, &ce) {
		t.Fatalf("图片上传失败应是明确失败：%v", err)
	}
	// 4. 企业选了个人账户
	info = enterpriseInfo()
	info["bank_account_type"] = "BANK_ACCOUNT_TYPE_PERSONAL"
	if _, err = newPlugin().Submit(context.Background(), &applyment.SubmitRequest{Env: newEnv(s), App: app(info), Files: newFiles()}); !errors.As(err, &ce) {
		t.Fatalf("企业个人账户应是明确失败：%v", err)
	}
	if n := s.count("POST /v3/applyment4sub/applyment/"); n != 0 {
		t.Fatalf("准备失败时不应发出申请单，实际 %d 次", n)
	}
}

// ---------------------------------------------------------------- 查询

func TestQueryStates(t *testing.T) {
	keys(t)
	const path = "GET /v3/applyment4sub/applyment/business_code/AP2026121100000001"
	cases := []struct {
		state  string
		status int16
	}{
		{"APPLYMENT_STATE_EDITTING", 1}, {"APPLYMENT_STATE_AUDITING", 1}, {"APPLYMENT_STATE_REJECTED", 5},
		{"APPLYMENT_STATE_TO_BE_CONFIRMED", 2}, {"APPLYMENT_STATE_TO_BE_SIGNED", 3}, {"APPLYMENT_STATE_SIGNING", 3},
		{"APPLYMENT_STATE_FINISHED", 4}, {"APPLYMENT_STATE_CANCELED", 6},
	}
	for _, tc := range cases {
		t.Run(tc.state, func(t *testing.T) {
			s := newServer(t)
			s.on(path, func(call) (int, any) {
				return 200, map[string]any{
					"business_code": "AP2026121100000001", "applyment_id": 2000002124775691, "sub_mchid": "1900000109",
					"sign_url":        "https://sign.example.com/s?applymentId=2000002124775691",
					"applyment_state": tc.state, "applyment_state_msg": "说明",
					"audit_detail": []map[string]string{{"field": "id_card_number", "field_name": "身份证号码", "reject_reason": "与照片不一致"}},
					"account_validation": map[string]any{
						"account_name": oaepSeal(&mchKey.PublicKey, "示例科技有限公司"), "account_no": oaepSeal(&mchKey.PublicKey, "6225880000000000"),
						"pay_amount": 124, "destination_account_number": "7222223333322332", "destination_account_name": "财付通支付科技有限公司",
						"destination_account_bank": "招商银行威盛大厦支行", "city": "深圳", "remark": "入驻验证", "deadline": "2026-12-20T23:59:59+08:00",
					},
				}
			})
			res, err := newPlugin().Query(context.Background(), &applyment.QueryRequest{Env: newEnv(s), App: app(nil)})
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.status || res.ThirdID != "2000002124775691" {
				t.Fatalf("状态应为 %d，得到 %+v", tc.status, res)
			}
			av := res.Ext["account_validation"].(map[string]any)
			if av["account_no"] == "6225880000000000" || !strings.HasSuffix(av["account_no"].(string), "0000") || av["pay_amount"] != "1.24" {
				t.Fatalf("汇款验证信息应解密后脱敏：%v", av)
			}
			switch tc.status {
			case 5:
				if !strings.Contains(res.Reason, "身份证号码：与照片不一致") {
					t.Fatalf("驳回原因不对：%q", res.Reason)
				}
			case 4:
				if res.SubConfig["sub_mchid"] != "1900000109" || res.SubMchID != "1900000109" {
					t.Fatalf("完成时应给出子通道参数：%+v", res)
				}
			default:
				if res.SubConfig != nil {
					t.Fatalf("未完成时不应给出子通道参数")
				}
			}
		})
	}
}

func TestQueryNotFoundAndUnknown(t *testing.T) {
	s := newServer(t)
	res, err := newPlugin().Query(context.Background(), &applyment.QueryRequest{Env: newEnv(s), App: app(nil)})
	if err != nil || !res.NotFound {
		t.Fatalf("上游没有这张申请单时应返回 NotFound：%+v %v", res, err)
	}
	s.on("GET /v3/applyment4sub/applyment/business_code/AP2026121100000001", func(call) (int, any) {
		return 200, `{"applyment_state":"APPLYMENT_STATE_FINISHED","applyment_id":1}`
	})
	_, err = newPlugin().Query(context.Background(), &applyment.QueryRequest{Env: newEnv(s), App: app(nil)})
	var ce *channel.Error
	if err == nil || errors.As(err, &ce) {
		t.Fatalf("已完成却没有子商户号应按结果未知处理：%v", err)
	}
}

// ---------------------------------------------------------------- 违规通知

func signedNotify(key *rsa.PrivateKey, apiKey, eventType string, resource any) *channel.NotifyRequest {
	plain, _ := json.Marshal(resource)
	body, _ := json.Marshal(map[string]any{
		"id": "EV-2026121100000001", "create_time": "2026-12-11T10:00:06+08:00", "event_type": eventType,
		"resource_type": "encrypt-resource", "summary": "商户违规通知",
		"resource": map[string]string{"algorithm": "AEAD_AES_256_GCM", "original_type": "violation", "nonce": "notifynonce1",
			"associated_data": "violation", "ciphertext": gcmSeal(apiKey, "notifynonce1", "violation", plain)},
	})
	ts := strconv.FormatInt(fixedNow.Unix(), 10)
	h := http.Header{}
	h.Set("Wechatpay-Timestamp", ts)
	h.Set("Wechatpay-Nonce", "cbnonce0123456789")
	h.Set("Wechatpay-Serial", testPubKeyID)
	h.Set("Wechatpay-Signature", rawSign(key, ts, "cbnonce0123456789", string(body)))
	return &channel.NotifyRequest{Method: http.MethodPost, Header: h, Body: body}
}

func TestViolationNotify(t *testing.T) {
	s := newServer(t)
	v := map[string]string{
		"sub_mchid": "1900000109", "company_name": "示例科技有限公司", "record_id": "RC0001", "punish_plan": "关闭支付权限",
		"punish_time": "2026-12-11T10:00:00+08:00", "punish_description": "涉嫌违规", "risk_type": "涉嫌欺诈", "risk_description": "交易异常",
	}
	p := newPlugin()
	res, err := p.Notify(context.Background(), newEnv(s), signedNotify(wxKey, testAPIKey, "VIOLATION.PUNISH", v))
	if err != nil {
		t.Fatal(err)
	}
	if res.Ack.Status != 200 || len(res.Risks) != 1 {
		t.Fatalf("应解析出一条管控记录：%+v", res)
	}
	r := res.Risks[0]
	if r.ThirdID != "RC0001" || r.SubMchID != "1900000109" || r.PunishType != "关闭支付权限" || r.PunishAt == "" || len(r.Raw) == 0 {
		t.Fatalf("管控记录不对：%+v", r)
	}

	// 伪造签名
	res, err = p.Notify(context.Background(), newEnv(s), signedNotify(evilKey, testAPIKey, "VIOLATION.PUNISH", v))
	if err == nil || res.Ack.Status/100 == 2 || len(res.Risks) != 0 {
		t.Fatalf("伪造的通知必须拒绝：%+v %v", res, err)
	}
	// APIv3 密钥不对（无法解密）
	if _, err = p.Notify(context.Background(), newEnv(s), signedNotify(wxKey, "fedcba9876543210fedcba9876543210", "VIOLATION.PUNISH", v)); err == nil {
		t.Fatal("无法解密的通知必须拒绝")
	}
	// 其它事件：验签通过后应答成功、不产生记录
	res, err = p.Notify(context.Background(), newEnv(s), signedNotify(wxKey, testAPIKey, "TRANSACTION.SUCCESS", map[string]string{}))
	if err != nil || res.Ack.Status != 200 || len(res.Risks) != 0 {
		t.Fatalf("其它事件应直接应答成功：%+v %v", res, err)
	}
}

func TestRegisterViolationNotifyURL(t *testing.T) {
	s := newServer(t)
	s.on("POST /v3/merchant-risk-manage/violation-notifications", func(c call) (int, any) {
		if c.Body["notify_url"] != "https://pay.example.com/applyment/notify/7" {
			t.Errorf("notify_url 不对：%v", c.Body)
		}
		return 200, `{"notify_url":"https://pay.example.com/applyment/notify/7"}`
	})
	msg, err := newPlugin().RunChannelAction(context.Background(), newEnv(s), "violation_notify")
	if err != nil || !strings.Contains(msg, "已登记") {
		t.Fatalf("登记失败：%q %v", msg, err)
	}
	// 已登记其它地址：改用 PUT
	s.on("GET /v3/merchant-risk-manage/violation-notifications", func(call) (int, any) {
		return 200, `{"notify_url":"https://old.example.com/notify"}`
	})
	s.on("PUT /v3/merchant-risk-manage/violation-notifications", func(call) (int, any) { return 200, `{}` })
	if _, err := newPlugin().RunChannelAction(context.Background(), newEnv(s), "violation_notify"); err != nil {
		t.Fatal(err)
	}
	if s.count("PUT /v3/merchant-risk-manage/violation-notifications") != 1 {
		t.Fatal("已有地址时应使用 PUT 更新")
	}
	// 非 https 站点直接拒绝
	env := newEnv(s)
	env.NotifyURL = "http://pay.example.com/applyment/notify/7"
	if _, err := newPlugin().RunChannelAction(context.Background(), env, "violation_notify"); err == nil {
		t.Fatal("非 https 回调地址应拒绝")
	}
}
