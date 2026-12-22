package config

import (
	"os"
	"regexp"
	"testing"
)

// compose 逐项列出传进容器的变量：.env.example 里写了、却没有列进去的变量在 .env 里设置了也不会生效。
func TestComposePassesDocumentedVariables(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile("../../" + p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	compose := read("deploy/docker-compose.yml")
	doc := read(".env.example") + read("deploy/.env.example")
	for _, m := range regexp.MustCompile(`(?m)^(?:# )?(GOEPAY_[A-Z0-9_]+)=`).FindAllStringSubmatch(doc, -1) {
		switch m[1] {
		case "GOEPAY_IMAGE", "GOEPAY_VERSION", "GOEPAY_BIND": // 只供 compose 自己插值
			continue
		}
		if !regexp.MustCompile(`(?m)^\s+` + m[1] + `:`).MatchString(compose) {
			t.Errorf("deploy/docker-compose.yml 没有把 %s 传进容器", m[1])
		}
	}
}
