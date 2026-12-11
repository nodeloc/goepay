// Package applyhttp 是后台与商户端进件接口共用的 HTTP 细节：材料上传的解析、材料文件的安全输出、
// 「保存成功但提交失败」时带申请 ID 与出错字段的失败信封。业务规则都在 service/applyment。
package applyhttp

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/applyment"
)

// Upload 是解析后的上传请求。
type Upload struct {
	ApplyChannelID int64
	MerchantID     int64 // 仅后台
	Kind           string
	Name           string
	Data           []byte
}

// ReadUpload 解析 multipart 上传：字段 file、apply_channel_id、kind、merchant_id（后台）。
// 文件超过 applyment.MaxFileSize 时返回 400；内容类型由 service 按魔数判断。
func ReadUpload(r *http.Request) (*Upload, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, model.BadRequest("请以 multipart/form-data 上传文件")
	}
	u := &Upload{}
	got := false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return nil, model.BadRequest("文件不能超过 5MB")
			}
			return nil, model.BadRequest("上传内容格式不正确")
		}
		name := part.FormName()
		if name == "file" {
			if got {
				_ = part.Close()
				return nil, model.BadRequest("一次只能上传一个文件")
			}
			got = true
			u.Name = part.FileName()
			data, err := io.ReadAll(io.LimitReader(part, applyment.MaxFileSize+1))
			_ = part.Close()
			if err != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					return nil, model.BadRequest("文件不能超过 5MB")
				}
				return nil, model.BadRequest("文件读取失败")
			}
			if len(data) > applyment.MaxFileSize {
				return nil, model.BadRequest("文件不能超过 5MB")
			}
			u.Data = data
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(part, 64))
		_ = part.Close()
		if err != nil {
			return nil, model.BadRequest("上传内容格式不正确")
		}
		v := string(raw)
		switch name {
		case "apply_channel_id":
			u.ApplyChannelID, _ = strconv.ParseInt(v, 10, 64)
		case "merchant_id":
			u.MerchantID, _ = strconv.ParseInt(v, 10, 64)
		case "kind":
			u.Kind = v
		}
	}
	if !got {
		return nil, model.BadRequest("请选择文件")
	}
	if u.ApplyChannelID <= 0 {
		return nil, model.BadRequest("请选择进件渠道")
	}
	return u, nil
}

// ServeFile 输出一份已解密的材料：图片 inline 显示，pdf 作为附件下载；禁止缓存与内容嗅探，并以严格 CSP 隔离。
func ServeFile(w http.ResponseWriter, f *model.ApplyFile, data []byte) {
	hd := w.Header()
	hd.Set("Content-Type", f.Mime)
	hd.Set("Content-Length", strconv.Itoa(len(data)))
	hd.Set("Cache-Control", "private, no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	disp := "inline"
	if f.Mime == "application/pdf" {
		disp = "attachment"
	}
	name := "file-" + strconv.FormatInt(f.ID, 10) + path.Ext(f.Name) // ASCII 回退名；扩展名由服务端按内容确定
	hd.Set("Content-Disposition", disp+`; filename="`+name+`"; filename*=UTF-8''`+url.PathEscape(f.Name))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// FailSave 输出新建 / 修改 / 提交的失败：业务错误时带上 {id, field}，前端据此跳到已保存的草稿与出错字段。
func FailSave(w http.ResponseWriter, r *http.Request, err error, row *model.ApplyMerchant) {
	data := map[string]any{}
	if row != nil {
		data["id"] = row.ID
	}
	var fe *applyment.FieldError
	if errors.As(err, &fe) && fe.Field != "" {
		data["field"] = fe.Field
	}
	if len(data) == 0 {
		httpx.Fail(w, r, err)
		return
	}
	httpx.FailData(w, r, err, data)
}
