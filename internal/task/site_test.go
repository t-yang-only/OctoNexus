package task

import (
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

func TestRegisterSiteTasksRegistersDefaultIntervals(t *testing.T) {
	tasksMu.RLock()
	_, syncExists := tasks[string(model.SettingKeySiteSyncInterval)]
	_, checkinExists := tasks[string(model.SettingKeySiteCheckinInterval)]
	tasksMu.RUnlock()
	if syncExists || checkinExists {
		t.Fatalf("site tasks unexpectedly pre-registered")
	}

	RegisterSiteTasks()

	tasksMu.RLock()
	syncEntry := tasks[string(model.SettingKeySiteSyncInterval)]
	checkinEntry := tasks[string(model.SettingKeySiteCheckinInterval)]
	tasksMu.RUnlock()
	if syncEntry == nil {
		t.Fatalf("site sync task was not registered")
	}
	if syncEntry.interval != 12*time.Hour || syncEntry.fn == nil {
		t.Fatalf("site sync task interval=%v fn=%v, want 12h with handler", syncEntry.interval, syncEntry.fn != nil)
	}
	if checkinEntry == nil {
		t.Fatalf("site checkin task was not registered")
	}
	if checkinEntry.interval != 24*time.Hour || checkinEntry.fn == nil {
		t.Fatalf("site checkin task interval=%v fn=%v, want 24h with handler", checkinEntry.interval, checkinEntry.fn != nil)
	}

	// 清理注册项, 避免影响同包其他测试。
	tasksMu.Lock()
	delete(tasks, string(model.SettingKeySiteSyncInterval))
	delete(tasks, string(model.SettingKeySiteCheckinInterval))
	tasksMu.Unlock()
}
