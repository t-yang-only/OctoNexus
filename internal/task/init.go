package task

import (
	"context"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/price"
	"github.com/charmbracelet/log"
)

const (
	TaskPriceUpdate      = "price_update"
	TaskStatsSave        = "stats_save"
	TaskCleanLLM         = "clean_llm"
	TaskLogCleanup       = "log_cleanup"
	TaskProxySubRefresh  = "proxy_subscription_refresh"
)

func Init() {
	priceUpdateIntervalHours, err := op.SettingGetInt(model.SettingKeyModelInfoUpdateInterval)
	if err != nil {
		log.Errorf("failed to get model info update interval: %v", err)
	} else {
		priceUpdateInterval := time.Duration(priceUpdateIntervalHours) * time.Hour
		// 注册价格更新任务
		Register(string(model.SettingKeyModelInfoUpdateInterval), priceUpdateInterval, true, func() {
			if err := price.UpdateLLMPrice(context.Background()); err != nil {
				log.Warnf("failed to update price info: %v", err)
			}
		})
	}

	// 注册统计保存任务
	statsSaveIntervalMinutes, err := op.SettingGetInt(model.SettingKeyStatsSaveInterval)
	if err != nil {
		log.Warnf("failed to get stats save interval: %v", err)
	} else {
		statsSaveInterval := time.Duration(statsSaveIntervalMinutes) * time.Minute
		Register(TaskStatsSave, statsSaveInterval, false, op.StatsSaveDBTask)
	}

	// 日志清理任务常驻注册, 是否真的删除由运行时读取的保留天数决定, 因此修改设置无需重启任务。
	Register(TaskLogCleanup, time.Hour, true, op.RequestLogCleanupTask)

	// Clash 订阅定时更新巡检: 每 5 分钟检查到期订阅，各订阅按自身 update_interval_minutes 触发刷新。
	Register(TaskProxySubRefresh, 5*time.Minute, false, op.ProxySubscriptionAutoRefreshTask)

	// 站点同步与自动签到任务按设置中的间隔注册, 设置页修改后由 task.Update 动态调整。
	RegisterSiteTasks()

	// 首次启用站点模型统计时从历史 request_logs 异步回填, 不阻塞服务启动。
	go op.StatsSiteModelBackfill(context.Background())
	// Token 监控日聚合首次启用时同样从历史 request_logs 异步回填, 不阻塞服务启动。
	go op.StatsMonitorBackfill(context.Background())
}
