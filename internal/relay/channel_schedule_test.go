package relay

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

func closedScheduleWindow() (string, string, []int, string) {
	day := (int(time.Now().UTC().Weekday()) + 3) % 7
	return "10:00", "11:00", []int{day}, "UTC"
}

func TestImageSelectionSkipsScheduledClosedChannel(t *testing.T) {
	Clear()
	defer Clear()

	var closedHits atomic.Int32
	closedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		closedHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"Q0xPU0VE"}]}`))
	}))
	defer closedUpstream.Close()

	var openHits atomic.Int32
	openUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":2,"data":[{"b64_json":"T1BFTg=="}]}`))
	}))
	defer openUpstream.Close()

	suffix := uniqueTestName("schedule")
	closedModel := "sched-closed-img-" + suffix
	openModel := "sched-open-img-" + suffix
	start, end, days, timezone := closedScheduleWindow()
	closedChannelID, closedGrantID := createTestChannelForServer(t, closedUpstream, closedModel, model.ProtocolOpenAIImage, func(detail *model.ChannelDetail) {
		detail.ScheduleEnabled = true
		detail.ScheduleStart = start
		detail.ScheduleEnd = end
		detail.ScheduleDays = days
		detail.ScheduleTimezone = timezone
	})
	_, openGrantID := createTestChannelForServer(t, openUpstream, openModel, model.ProtocolOpenAIImage, func(detail *model.ChannelDetail) {
		detail.ScheduleEnabled = true
		detail.ScheduleStart = "00:00"
		detail.ScheduleEnd = "00:00"
		detail.ScheduleDays = []int{}
	})

	// 定时关闭的渠道即使在分组中排在前面, 也应被跳过并落到下一个可用成员。
	groupName := "sched-group-" + suffix
	createTestGroup(t, groupName, model.GroupModeFailover, []int{closedGrantID, openGrantID}, nil)
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newImageTestEngine(apiKeyID, nil))
	defer server.Close()

	body := fmt.Sprintf(`{"model":%q,"prompt":"a cat"}`, groupName)
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/images/generations", strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status=%d want 200", response.StatusCode)
	}
	if closedHits.Load() != 0 {
		t.Fatalf("scheduled-closed channel was called %d times", closedHits.Load())
	}
	if openHits.Load() != 1 {
		t.Fatalf("open channel hits=%d want 1", openHits.Load())
	}

	// 分组内只有定时关闭的渠道时不发起任何上游请求, 直接返回无可用渠道。
	closedOnlyGroup := "sched-closed-group-" + suffix
	createTestGroup(t, closedOnlyGroup, model.GroupModeFailover, []int{closedGrantID}, nil)
	body = fmt.Sprintf(`{"model":%q,"prompt":"a cat"}`, closedOnlyGroup)
	req, err = http.NewRequest(http.MethodPost, server.URL+"/v1/images/generations", strings.NewReader(body))
	if err != nil {
		t.Fatalf("new closed-only request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do closed-only request: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("closed-only status=%d want 503", response.StatusCode)
	}
	if closedHits.Load() != 0 {
		t.Fatalf("closed-only group called closed upstream %d times (channel %d)", closedHits.Load(), closedChannelID)
	}
}
