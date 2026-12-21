package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/gin-gonic/gin"
)

func init() {
	router.NewGroupRouter("/api/v1/channel").
		Use(middleware.Auth()).
		AddRoute(
			router.NewRoute("/balance", http.MethodGet).
				Handle(getChannelBalance),
		)
}

// getChannelBalance 返回指定渠道下各凭据的余额查询结果。
// 凭据明文只用于请求上游, 不出现在响应与日志中。
func getChannelBalance(c *gin.Context) {
	id, err := strconv.Atoi(c.Query("channel_id"))
	if err != nil || id <= 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	balances, err := op.ChannelBalances(c.Request.Context(), id)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			resp.Error(c, http.StatusNotFound, err.Error())
			return
		}
		resp.Error(c, http.StatusBadGateway, err.Error())
		return
	}
	resp.Success(c, balances)
}
