package resp

import (
	"net/http"

	"github.com/bestruirui/octopus/internal/apperror"
	"github.com/gin-gonic/gin"
)

// appErrorResponse 是带稳定错误码与参数的错误响应体, 与成功响应共用 code/message 字段。
type appErrorResponse struct {
	Code      int            `json:"code"`
	ErrorCode string         `json:"error_code,omitempty"`
	Message   string         `json:"message"`
	Params    map[string]any `json:"params,omitempty"`
}

// ErrorWithAppError 按 apperror 中的状态码/错误码/参数输出错误响应, 无状态码时回退 fallbackStatus。
func ErrorWithAppError(c *gin.Context, fallbackStatus int, err error) {
	status := fallbackStatus
	if appStatus := apperror.Status(err); appStatus != 0 {
		status = appStatus
	}
	c.AbortWithStatusJSON(status, appErrorResponse{
		Code:      status,
		ErrorCode: apperror.Code(err),
		Message:   apperror.Message(err),
		Params:    apperror.Params(err),
	})
}

func InvalidJSON(c *gin.Context) {
	ErrorWithAppError(c, http.StatusBadRequest, apperror.InvalidJSON(ErrInvalidJSON))
}

func InvalidParam(c *gin.Context) {
	ErrorWithAppError(c, http.StatusBadRequest, apperror.InvalidParam(ErrInvalidParam))
}
