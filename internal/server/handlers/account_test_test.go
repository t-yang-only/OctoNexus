package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/bestruirui/octopus/internal/accounttest"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
)

var accountTestHandlerMu sync.Mutex

type accountTestEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func TestAccountTestTargetsAndFingerprintValidation(t *testing.T) {
	accountTestHandlerMu.Lock()
	defer accountTestHandlerMu.Unlock()
	setupSettingBackupHandlerDB(t)
	t.Setenv("OCTONEXUS_DUBIAS_DIR", t.TempDir())
	t.Setenv("OCTONEXUS_ACCOUNT_TEST_HISTORY", filepath.Join(t.TempDir(), "history.json"))

	detail := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{Name: "fp-target-channel", Enabled: true, BaseURL: "https://example.com"},
		Keys:          []model.ChannelKeyConfig{{Name: "default", Key: "sk-test", Enabled: true}},
		Models:        []string{"gpt-6.3-astra"},
		Grants: []model.ChannelGrantConfig{{
			ModelName: "gpt-6.3-astra",
			KeyName:   "default",
			Protocols: model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse,
		}},
	}
	if _, err := op.ChannelCreate(detail, t.Context()); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/account-test/targets", nil)
	getAccountTestTargets(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("targets status=%d body=%s", rec.Code, rec.Body.String())
	}
	var targetsEnv accountTestEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &targetsEnv); err != nil {
		t.Fatalf("decode targets: %v", err)
	}
	var targets accounttest.TargetList
	if err := json.Unmarshal(targetsEnv.Data, &targets); err != nil {
		t.Fatalf("decode target list: %v", err)
	}
	if len(targets.Accounts) != 1 || targets.Accounts[0].KeyName != "default" ||
		targets.Accounts[0].Model != "gpt-6.3-astra" || targets.Accounts[0].Protocols == 0 {
		t.Fatalf("unexpected targets: %+v", targets)
	}
	if len(targets.Models) != 1 || targets.Models[0] != "gpt-6.3-astra" {
		t.Fatalf("unexpected models: %+v", targets.Models)
	}

	statusRec := httptest.NewRecorder()
	statusCtx, _ := gin.CreateTestContext(statusRec)
	statusCtx.Request = httptest.NewRequest(http.MethodGet, "/api/v1/account-test/fingerprint/status", nil)
	getFingerprintStatus(statusCtx)
	var statusEnv accountTestEnvelope
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusEnv); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	var status accounttest.FingerprintStatus
	if err := json.Unmarshal(statusEnv.Data, &status); err != nil {
		t.Fatalf("decode status data: %v", err)
	}
	if status.Ready {
		t.Fatalf("status should not be ready without a cache: %+v", status)
	}

	// Invalid JSON body and missing channel validation errors.
	invalidCtx, invalidRec := newSettingTestContext(http.MethodPost, "/api/v1/account-test/fingerprint/run", bytes.NewBufferString("{"), "application/json")
	runFingerprintTest(invalidCtx)
	if invalidRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON status=%d body=%s", invalidRec.Code, invalidRec.Body.String())
	}
	missingCtx, missingRec := newSettingTestContext(http.MethodPost, "/api/v1/account-test/fingerprint/run", bytes.NewBufferString(`{"channel_id":9999,"model":"x"}`), "application/json")
	runFingerprintTest(missingCtx)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("missing channel status=%d body=%s", missingRec.Code, missingRec.Body.String())
	}
}

func TestAccountTestHistoryHandlers(t *testing.T) {
	accountTestHandlerMu.Lock()
	defer accountTestHandlerMu.Unlock()
	setupSettingBackupHandlerDB(t)
	historyFile := filepath.Join(t.TempDir(), "history.json")
	t.Setenv("OCTONEXUS_ACCOUNT_TEST_HISTORY", historyFile)

	result := accounttest.FingerprintResult{
		ID:             "r1",
		BatchID:        "batch-1",
		ChannelID:      1,
		ChannelName:    "channel",
		KeyName:        "default",
		Model:          "gpt-6.3-astra",
		Status:         "completed",
		StartedAt:      "2026-12-22T00:00:00Z",
		FinishedAt:     "2026-12-22T00:00:01Z",
		DurationMS:     1000,
		Candidates:     []accounttest.FingerprintCandidate{},
		Samples:        []accounttest.FingerprintSample{},
		Warnings:       []string{},
		ResponseModels: []string{},
	}
	if err := accounttest.AppendHistory(result); err != nil {
		t.Fatalf("append history: %v", err)
	}

	gin.SetMode(gin.TestMode)
	listRec := httptest.NewRecorder()
	listCtx, _ := gin.CreateTestContext(listRec)
	listCtx.Request = httptest.NewRequest(http.MethodGet, "/api/v1/account-test/history", nil)
	listFingerprintHistory(listCtx)
	var envelope accountTestEnvelope
	if err := json.Unmarshal(listRec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	var history accounttest.HistoryResponse
	if err := json.Unmarshal(envelope.Data, &history); err != nil {
		t.Fatalf("decode history data: %v", err)
	}
	if len(history.Batches) != 1 || len(history.Batches[0].Items) != 1 {
		t.Fatalf("unexpected history: %+v", history)
	}

	deleteRec := httptest.NewRecorder()
	deleteCtx, _ := gin.CreateTestContext(deleteRec)
	deleteCtx.Params = gin.Params{{Key: "id", Value: "batch-1"}}
	deleteCtx.Request = httptest.NewRequest(http.MethodDelete, "/api/v1/account-test/history/batch-1", nil)
	deleteFingerprintHistoryBatch(deleteCtx)
	if deleteRec.Code != http.StatusOK {
		t.Fatalf("delete batch status=%d body=%s", deleteRec.Code, deleteRec.Body.String())
	}
	if len(accounttest.ListHistory().Batches) != 0 {
		t.Fatalf("batch was not deleted")
	}
}

func TestCapabilityHandlers(t *testing.T) {
	accountTestHandlerMu.Lock()
	defer accountTestHandlerMu.Unlock()
	setupSettingBackupHandlerDB(t)
	t.Setenv("OCTONEXUS_CAPABILITY_HISTORY", filepath.Join(t.TempDir(), "capability.json"))

	gin.SetMode(gin.TestMode)
	catalogRec := httptest.NewRecorder()
	catalogCtx, _ := gin.CreateTestContext(catalogRec)
	catalogCtx.Request = httptest.NewRequest(http.MethodGet, "/api/v1/account-test/capability/catalog", nil)
	getCapabilityCatalog(catalogCtx)
	if catalogRec.Code != http.StatusOK {
		t.Fatalf("catalog status=%d body=%s", catalogRec.Code, catalogRec.Body.String())
	}
	var envelope accountTestEnvelope
	if err := json.Unmarshal(catalogRec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode catalog envelope: %v", err)
	}
	var catalog accounttest.CapabilityCatalog
	if err := json.Unmarshal(envelope.Data, &catalog); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	if len(catalog.Cases) != 19 || len(catalog.DefaultCaseIDs) != 8 || len(catalog.FullCaseIDs) != 16 {
		t.Fatalf("unexpected catalog counts: %+v", catalog)
	}

	invalidCtx, invalidRec := newSettingTestContext(http.MethodPost, "/api/v1/account-test/capability/run", bytes.NewBufferString("{"), "application/json")
	runCapabilityBenchmark(invalidCtx)
	if invalidRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid capability run status=%d body=%s", invalidRec.Code, invalidRec.Body.String())
	}
	missingCtx, missingRec := newSettingTestContext(http.MethodPost, "/api/v1/account-test/capability/run", bytes.NewBufferString(`{"channel_id":9999,"model":"x"}`), "application/json")
	runCapabilityBenchmark(missingCtx)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("missing channel capability run status=%d body=%s", missingRec.Code, missingRec.Body.String())
	}

	result := accounttest.CapabilityResult{
		ID: "cap-r1", BatchID: "cap-b1", ChannelID: 1, ChannelName: "channel", KeyName: "default",
		Model: "gpt-test", CaseIDs: []string{"ifeval1075"}, Status: "completed",
		StartedAt: "2026-12-22T00:00:00Z", FinishedAt: "2026-12-22T00:00:01Z", DurationMS: 1000,
		Aggregate: accounttest.CapabilityAggregate{TotalCases: 1, Categories: []accounttest.CapabilityCategory{}},
		Cases:     []accounttest.CapabilityCaseResult{},
	}
	if err := accounttest.AppendCapabilityHistory(result); err != nil {
		t.Fatalf("append capability history: %v", err)
	}
	listRec := httptest.NewRecorder()
	listCtx, _ := gin.CreateTestContext(listRec)
	listCtx.Request = httptest.NewRequest(http.MethodGet, "/api/v1/account-test/capability/history", nil)
	listCapabilityHistory(listCtx)
	var historyEnvelope accountTestEnvelope
	if err := json.Unmarshal(listRec.Body.Bytes(), &historyEnvelope); err != nil {
		t.Fatalf("decode capability history: %v", err)
	}
	var history accounttest.CapabilityHistoryResponse
	if err := json.Unmarshal(historyEnvelope.Data, &history); err != nil {
		t.Fatalf("decode capability history data: %v", err)
	}
	if len(history.Batches) != 1 || len(history.Batches[0].Items) != 1 {
		t.Fatalf("unexpected capability history: %+v", history)
	}
	deleteRec := httptest.NewRecorder()
	deleteCtx, _ := gin.CreateTestContext(deleteRec)
	deleteCtx.Params = gin.Params{{Key: "id", Value: "cap-b1"}}
	deleteCtx.Request = httptest.NewRequest(http.MethodDelete, "/api/v1/account-test/capability/history/cap-b1", nil)
	deleteCapabilityHistoryBatch(deleteCtx)
	if deleteRec.Code != http.StatusOK || len(accounttest.ListCapabilityHistory().Batches) != 0 {
		t.Fatalf("capability history delete failed: status=%d body=%s", deleteRec.Code, deleteRec.Body.String())
	}
}
