package httpx

import (
	"errors"
	"net/http"

	"github.com/nodeloc/goepay/internal/model"
)

// FailData 与 Fail 相同，但业务错误（*model.BizError）的失败信封额外带上 data，
// 供前端定位（例如「已保存为草稿但提交失败」时给出申请 ID 与出错字段）。非业务错误按 Fail 处理，不带 data。
func FailData(w http.ResponseWriter, r *http.Request, err error, data any) {
	var be *model.BizError
	if data == nil || !errors.As(err, &be) || be.HTTPStatus >= 500 {
		Fail(w, r, err)
		return
	}
	status := be.HTTPStatus
	if status < 400 || status > 599 {
		status = http.StatusUnprocessableEntity
	}
	code := be.Code
	if code == 0 {
		code = status
	}
	JSON(w, status, Envelope{Code: code, Msg: be.Msg, Data: data})
}
