package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
)

var testSeq atomic.Int64

// TestMain 初始化进程内 SQLite 测试库与各缓存, 供本包端到端转发测试复用。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "octopus-relay-test-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create test temp dir: %v\n", err)
		os.Exit(1)
	}
	if err := db.InitDB("sqlite", filepath.Join(dir, "test.db"), false); err != nil {
		fmt.Fprintf(os.Stderr, "init test db: %v\n", err)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	if err := op.InitCache(); err != nil {
		fmt.Fprintf(os.Stderr, "init test cache: %v\n", err)
		_ = db.Close()
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	_ = db.Close()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func uniqueTestName(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), testSeq.Add(1))
}

// createTestChannel 创建带单个凭据, 模型与授权的测试渠道; configure 可在创建前覆盖渠道配置。
func createTestChannel(t *testing.T, modelName string, protocols model.Protocol, configure func(*model.ChannelDetail)) (int, int) {
	t.Helper()
	channelName := uniqueTestName("channel-" + modelName)
	detail := model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    channelName,
			Enabled: true,
			BaseURL: "http://127.0.0.1:1",
		},
		Keys: []model.ChannelKeyConfig{
			{Name: "default", Key: "upstream-secret", Enabled: true},
		},
		Models: []string{modelName},
		Grants: []model.ChannelGrantConfig{
			{ModelName: modelName, KeyName: "default", Protocols: protocols},
		},
	}
	if configure != nil {
		configure(&detail)
	}
	created, err := op.ChannelCreate(&detail, context.Background())
	if err != nil {
		t.Fatalf("create test channel: %v", err)
	}
	for _, candidate := range op.ChannelGrantCandidates() {
		if candidate.ChannelID == created.ID && candidate.ModelName == modelName && candidate.KeyName == "default" {
			return created.ID, candidate.ID
		}
	}
	t.Fatalf("grant for channel %d model %q not found", created.ID, modelName)
	return 0, 0
}

// createTestChannelForServer 创建指向 httptest 上游的渠道。
func createTestChannelForServer(t *testing.T, server *httptest.Server, modelName string, protocols model.Protocol, configure func(*model.ChannelDetail)) (int, int) {
	t.Helper()
	return createTestChannel(t, modelName, protocols, func(detail *model.ChannelDetail) {
		detail.BaseURL = server.URL
		if configure != nil {
			configure(detail)
		}
	})
}

// createTestGroup 创建分组并返回创建后的配置。
func createTestGroup(t *testing.T, name string, mode model.GroupMode, grantIDs []int, configure func(*model.GroupRelayConfig)) model.Group {
	t.Helper()
	cfg := model.DefaultGroupRelayConfig()
	cfg.MemberMaxAttempts = 1
	cfg.MemberRetryIntervalSeconds = 1
	cfg.MemberCooldownSeconds = 60
	if configure != nil {
		configure(&cfg)
	}
	items := make([]model.GroupItemInput, 0, len(grantIDs))
	for _, grantID := range grantIDs {
		items = append(items, model.GroupItemInput{ChannelGrantID: grantID})
	}
	group, err := op.GroupCreate(&model.GroupCreateRequest{
		Name:        name,
		Mode:        mode,
		RelayConfig: cfg,
		Items:       items,
	}, context.Background())
	if err != nil {
		t.Fatalf("create test group: %v", err)
	}
	// 手动模式必须显式指定当前成员, 否则 pickGroupItem 按设计返回零值等待人工切换。
	if group.Mode == model.GroupModeManual && len(group.Items) > 0 {
		activeItemID := group.Items[0].ID
		updated, updateErr := op.GroupUpdate(group.ID, &model.GroupUpdateRequest{ActiveItemID: &activeItemID}, context.Background())
		if updateErr != nil {
			t.Fatalf("activate manual group item: %v", updateErr)
		}
		group = updated
	}
	return *group
}

// createTestAPIKey 创建测试 API Key 并返回其主键。
func createTestAPIKey(t *testing.T) int {
	t.Helper()
	suffix := uniqueTestName("key")
	apiKey := &model.APIKey{
		Name:    "test-" + suffix,
		APIKey:  "sk-" + suffix,
		Enabled: true,
	}
	if err := op.APIKeyCreate(apiKey, context.Background()); err != nil {
		t.Fatalf("create test api key: %v", err)
	}
	return apiKey.ID
}

// newRelayTestEngine 构造挂载指定转发处理器的最小 gin 引擎, 并注入测试 API Key 上下文。
func newRelayTestEngine(apiKeyID int, supportedModels []string, register func(*gin.Engine)) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("api_key_id", apiKeyID)
		if supportedModels != nil {
			c.Set("supported_models", supportedModels)
		}
		c.Next()
	})
	register(engine)
	return engine
}

// findFinishedRequestState 按请求模型名(=分组名)查找最新请求状态。
func findFinishedRequestState(t *testing.T, modelName string) RequestState {
	t.Helper()
	snapshot, stream := OpenRequestStream()
	CloseRequestStream(stream)
	var found *RequestState
	for i := range snapshot {
		if snapshot[i].Model == modelName {
			if found == nil || snapshot[i].ID > found.ID {
				state := snapshot[i]
				found = &state
			}
		}
	}
	if found == nil {
		t.Fatalf("request state for model %q not found", modelName)
	}
	return *found
}

// decodeJSONBody 读取并解析 JSON 用于测试断言。
func decodeJSONBody(t *testing.T, body io.Reader) map[string]any {
	t.Helper()
	raw, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("decode json %q: %v", string(raw), err)
	}
	return parsed
}

// doJSONRequest 发起 JSON POST 请求并返回响应。
func doJSONRequest(t *testing.T, method, target, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	return resp
}
