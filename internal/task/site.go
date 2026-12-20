package task

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/site"
	"github.com/charmbracelet/log"
)

const (
	TaskSiteSync    = "site_sync"
	TaskSiteCheckin = "site_checkin"

	defaultSiteSyncIntervalHours    = 12
	defaultSiteCheckinIntervalHours = 24
)

// RegisterSiteTasks 注册站点同步与站点签到后台任务。
// 任务名使用设置键名, 与设置页修改间隔时的 task.Update 对齐; 设置缺失或非法时回退默认值。
// 由 task.Init 调用(避免直接修改 init.go)。
func RegisterSiteTasks() {
	Register(string(model.SettingKeySiteSyncInterval), siteTaskInterval(model.SettingKeySiteSyncInterval, defaultSiteSyncIntervalHours), true, SiteSyncTask)
	Register(string(model.SettingKeySiteCheckinInterval), siteTaskInterval(model.SettingKeySiteCheckinInterval, defaultSiteCheckinIntervalHours), true, SiteCheckinTask)
}

func siteTaskInterval(key model.SettingKey, fallbackHours int) time.Duration {
	hours := fallbackHours
	if value, err := op.SettingGetString(key); err == nil {
		if parsed, parseErr := strconv.Atoi(strings.TrimSpace(value)); parseErr == nil && parsed > 0 {
			hours = parsed
		}
	}
	return time.Duration(hours) * time.Hour
}

func SiteSyncTask() {
	log.Debugf("site sync task started")
	startTime := time.Now()
	defer func() {
		log.Debugf("site sync task finished, update time: %s", time.Since(startTime))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	site.SyncAll(ctx)
}

func SiteCheckinTask() {
	log.Debugf("site checkin task started")
	startTime := time.Now()
	defer func() {
		log.Debugf("site checkin task finished, update time: %s", time.Since(startTime))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	site.CheckinAll(ctx)
}
