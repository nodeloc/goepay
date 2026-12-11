package admin

import (
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
)

// 通道参数里的「信任锚」与密钥重填规则。
//
// 通道（以及子通道、进件渠道）的参数分两类：密钥类（Secret，后台不回显）与普通项。保存时密钥类留空表示
// 「保持不变」，这本身没有问题；问题在于普通项里有两种能决定密钥用途的东西：
//
//   - 接口 / 网关地址：密钥、签名后的请求会被发往这里。只改地址、密钥留空，已保存的密钥就被发给了新地址；
//   - 验签用的公钥、证书、Webhook 标识：平台靠它判断「上游说这笔钱付了」是不是真的。
//     换成自己的公钥，就能伪造支付成功通知。
//
// 所以这两类输入（下称信任类输入）一旦变化，就不再默认沿用已保存的密钥：必须在同一次保存里把密钥
// 重新填一遍（填回原值也可以——要的是「操作者确实掌握这些密钥」）。信任类输入按参数名与标题识别
// （插件的 Input 定义里没有专门的标记），识别规则由 TestTrustInputs 对全部内置插件逐项钉住。

// isURLInput 判断是否为填写接口 / 网关地址的输入（值是一个 URL）。按 key 的下划线分段判断，避免子串误伤。
func isURLInput(def channel.Input) bool {
	if def.Secret || def.Type == channel.InputSelect || def.Type == channel.InputRadio {
		return false
	}
	k := strings.ToLower(def.Key)
	if strings.Contains(k, "api_base") {
		return true
	}
	for _, tok := range strings.Split(k, "_") {
		switch {
		case tok == "url", tok == "uri", tok == "gateway", tok == "endpoint", strings.HasSuffix(tok, "url"):
			return true
		}
	}
	return strings.Contains(def.Label, "地址") || strings.Contains(def.Label, "网关")
}

// isEndpointInput 判断是否为决定「请求发往哪里」的输入：接口 / 网关地址、主机名，或在正式 / 沙箱环境之间切换的选项。
func isEndpointInput(def channel.Input) bool {
	if def.Secret {
		return false
	}
	if isURLInput(def) {
		return true
	}
	k := strings.ToLower(def.Key)
	for _, tok := range strings.Split(k, "_") {
		switch tok {
		case "host", "domain", "sandbox", "env", "environment":
			return true
		}
	}
	return k == "mode" || strings.Contains(def.Label, "域名")
}

// isVerifyInput 判断是否为验签用的公钥 / 证书 / Webhook 标识类输入。
func isVerifyInput(def channel.Input) bool {
	if def.Secret {
		return false
	}
	k := strings.ToLower(def.Key)
	for _, part := range []string{"cert", "public_key", "pubkey", "webhook_id"} {
		if strings.Contains(k, part) {
			return true
		}
	}
	return strings.Contains(def.Label, "公钥") || strings.Contains(def.Label, "证书") || strings.Contains(def.Label, "Webhook ID")
}

func isTrustInput(def channel.Input) bool { return isEndpointInput(def) || isVerifyInput(def) }

// trustInputKeys 返回一组输入里的信任类输入的 key（给前端：这些项改动后要提示重新填写密钥）。
func trustInputKeys(inputs []channel.Input) []string {
	out := []string{}
	for _, def := range inputs {
		if isTrustInput(def) {
			out = append(out, def.Key)
		}
	}
	return out
}

// storedConfig 是已保存参数的只读视图：普通项的当前值、密钥项是否已设置及其掩码。
// 通道能拿到明文参数（见 storedFromPlain）；子通道与进件渠道只从 service 拿到脱敏视图，也够用。
type storedConfig struct {
	plain  map[string]string // 普通项的当前值
	set    map[string]bool   // 各项是否已填写
	masked map[string]string // 密钥项的掩码（secret.Mask(v, 2)）
}

func storedFromPlain(inputs []channel.Input, old map[string]string) storedConfig {
	st := storedConfig{plain: map[string]string{}, set: map[string]bool{}, masked: map[string]string{}}
	for _, def := range inputs {
		v := old[def.Key]
		st.set[def.Key] = v != ""
		if def.Secret {
			if v != "" {
				st.masked[def.Key] = secret.Mask(v, 2)
			}
			continue
		}
		st.plain[def.Key] = v
	}
	return st
}

// secretsToReenter 找出本次提交里发生变化的信任类输入，以及因此必须重新填写、但本次没有填的密钥类输入。
// 没有信任类输入变化时两个返回值都为空。
// 把地址类输入清空（回到插件内置的官方地址）不算变化；公钥、证书被清空算（清空可能意味着不再验签）。
func secretsToReenter(inputs []channel.Input, old storedConfig, in map[string]string) (changed, missing []channel.Input) {
	for _, def := range inputs {
		if !isTrustInput(def) {
			continue
		}
		v, given := in[def.Key]
		if !given {
			continue
		}
		v = strings.TrimSpace(v)
		if v == old.plain[def.Key] || (v == "" && isEndpointInput(def) && !isVerifyInput(def)) {
			continue
		}
		changed = append(changed, def)
	}
	if len(changed) == 0 {
		return nil, nil
	}
	for _, def := range inputs {
		if !def.Secret || !old.set[def.Key] {
			continue
		}
		v := strings.TrimSpace(in[def.Key])
		if v == "" || v == old.masked[def.Key] {
			missing = append(missing, def)
		}
	}
	return changed, missing
}

func inputLabels(defs []channel.Input) string {
	labels := make([]string, 0, len(defs))
	for _, d := range defs {
		labels = append(labels, "「"+d.Label+"」")
	}
	return strings.Join(labels, "、")
}

// reentryError 组装「请重新填写密钥」的提示：列出是哪些改动触发的、要重填哪些项。
func reentryError(changed, missing []channel.Input) error {
	return model.BadRequest("本次修改了%s：为防止已保存的密钥被用到新的地址或新的验签公钥上，请在同一次保存里重新填写%s（可以填回原值）",
		inputLabels(changed), inputLabels(missing))
}

// checkSecretReentry 是子通道、进件渠道用的整体校验（它们的参数合并在 service 里做，这里只在提交前把关）。
func checkSecretReentry(inputs []channel.Input, old storedConfig, in map[string]string) error {
	if changed, missing := secretsToReenter(inputs, old, in); len(missing) > 0 {
		return reentryError(changed, missing)
	}
	return nil
}

// checkEndpointValues 在保存前校验地址类输入的格式：必须是带主机名的 http(s) 地址，不能带用户名密码；
// requireHTTPS（生产环境）时必须是 https。运行时 chutil.BaseURL 还会再拦一次，这里是为了保存时就给出明确提示。
func checkEndpointValues(inputs []channel.Input, cfg map[string]string, requireHTTPS bool) error {
	for _, def := range inputs {
		v := strings.TrimSpace(cfg[def.Key])
		if v == "" || !isURLInput(def) {
			continue
		}
		u, err := url.Parse(v)
		switch {
		case err != nil, u.Scheme != "http" && u.Scheme != "https", u.Hostname() == "":
			return model.BadRequest("「%s」必须以 http:// 或 https:// 开头", def.Label)
		case u.User != nil:
			return model.BadRequest("「%s」不能包含用户名或密码", def.Label)
		case requireHTTPS && u.Scheme != "https":
			return model.BadRequest("生产环境的「%s」必须使用 https://", def.Label)
		}
	}
	return nil
}
