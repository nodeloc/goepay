package paypage

import (
	"html/template"
	"strconv"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

// qrQuiet 是二维码四周留白的模块数（页面上的白色卡片还会再留一圈内边距）。
const qrQuiet = 2

// qrSVG 在服务端把内容编码成二维码，输出一段内联 SVG（白底黑码，深色模式下同样可扫）。
// SVG 只由码点坐标构成，不含任何来自内容的文本，因此可以安全地作为 HTML 输出。
func qrSVG(content string) (template.HTML, error) {
	q, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return "", err
	}
	q.DisableBorder = true
	bm := q.Bitmap()
	n := len(bm)
	size := strconv.Itoa(n + 2*qrQuiet)

	var b strings.Builder
	b.Grow(n * n * 6)
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 `)
	b.WriteString(size + " " + size)
	b.WriteString(`" shape-rendering="crispEdges" role="img" aria-label="支付二维码"><rect width="100%" height="100%" fill="#fff"/><path fill="#000" d="`)
	for y, row := range bm {
		for x := 0; x < n; {
			if !row[x] {
				x++
				continue
			}
			start := x
			for x < n && row[x] {
				x++
			}
			// 同一行连续的黑色模块合并成一个矩形
			b.WriteString("M")
			b.WriteString(strconv.Itoa(start + qrQuiet))
			b.WriteString(" ")
			b.WriteString(strconv.Itoa(y + qrQuiet))
			b.WriteString("h")
			b.WriteString(strconv.Itoa(x - start))
			b.WriteString("v1h-")
			b.WriteString(strconv.Itoa(x - start))
			b.WriteString("z")
		}
	}
	b.WriteString(`"/></svg>`)
	return template.HTML(b.String()), nil
}
