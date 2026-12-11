package chutil

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"sort"
	"strings"
)

// MaxXMLSize 是 ParseFlatXML 接受的默认最大报文长度。上游的通知与应答都只有几 KB。
const MaxXMLSize = 64 << 10

// maxXMLFields 限制字段数，避免构造的报文占用过多内存。
const maxXMLFields = 4096

// ParseFlatXML 解析形如 <xml><k>v</k>…</xml> 的单层 XML。
//
// 安全约束：
//   - 报文超过 maxSize（<=0 时取 MaxXMLSize）直接拒绝；
//   - 出现 DOCTYPE / ENTITY 等指令一律拒绝——Go 的解析器本身不会展开外部实体，
//     这里再显式禁止，杜绝 XXE 与实体膨胀；
//   - 不允许嵌套元素，字段数有上限。
func ParseFlatXML(data []byte, maxSize int) (map[string]string, error) {
	if maxSize <= 0 {
		maxSize = MaxXMLSize
	}
	if len(data) == 0 {
		return nil, errors.New("XML 报文为空")
	}
	if len(data) > maxSize {
		return nil, errors.New("XML 报文过大")
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	out := make(map[string]string, 16)
	var (
		depth int
		key   string
		val   strings.Builder
	)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("XML 格式不正确")
		}
		switch t := tok.(type) {
		case xml.Directive:
			return nil, errors.New("XML 中不允许出现 DOCTYPE/ENTITY 声明")
		case xml.StartElement:
			depth++
			switch depth {
			case 1:
			case 2:
				key = t.Name.Local
				val.Reset()
			default:
				return nil, errors.New("XML 不允许嵌套元素")
			}
		case xml.CharData:
			if depth == 2 {
				val.Write(t)
			}
		case xml.EndElement:
			if depth == 2 {
				if len(out) >= maxXMLFields {
					return nil, errors.New("XML 字段过多")
				}
				out[key] = strings.TrimSpace(val.String())
			}
			depth--
		}
	}
	if depth != 0 || len(out) == 0 {
		return nil, errors.New("XML 格式不正确")
	}
	return out, nil
}

// BuildFlatXML 生成 <xml><k>v</k>…</xml>，键按升序排列（输出稳定），值做 XML 转义，空值跳过。
func BuildFlatXML(params map[string]string) []byte {
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if v != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b bytes.Buffer
	b.WriteString("<xml>")
	for _, k := range keys {
		b.WriteString("<" + k + ">")
		_ = xml.EscapeText(&b, []byte(params[k]))
		b.WriteString("</" + k + ">")
	}
	b.WriteString("</xml>")
	return b.Bytes()
}
