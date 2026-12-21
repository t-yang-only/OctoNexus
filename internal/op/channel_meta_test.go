package op

import (
	"context"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func baseChannelDetailForMeta(name string, modelNames ...string) *model.ChannelDetail {
	grants := make([]model.ChannelGrantConfig, 0, len(modelNames))
	for _, modelName := range modelNames {
		grants = append(grants, model.ChannelGrantConfig{
			ModelName: modelName,
			KeyName:   "default",
			Protocols: model.ProtocolOpenAIChatCompletion,
		})
	}
	return &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    name,
			Enabled: true,
			BaseURL: "https://example.test",
		},
		Keys:      []model.ChannelKeyConfig{{Name: "default", Key: "secret-meta", Enabled: true}},
		Models:    modelNames,
		Grants:    grants,
		ModelMeta: nil,
	}
}

func TestNormalizeChannelDetailModelMeta(t *testing.T) {
	cases := []struct {
		name    string
		meta    map[string]model.ChannelModelMeta
		wantErr string
	}{
		{
			name:    "unknown key rejected",
			meta:    map[string]model.ChannelModelMeta{"missing": {MaxContextTokens: 1}},
			wantErr: "does not belong to channel models",
		},
		{
			name:    "empty key rejected",
			meta:    map[string]model.ChannelModelMeta{"   ": {MaxContextTokens: 1}},
			wantErr: "channel model meta key is required",
		},
		{
			name:    "negative context rejected",
			meta:    map[string]model.ChannelModelMeta{"gpt-a": {MaxContextTokens: -1}},
			wantErr: "max_context_tokens must be non-negative",
		},
		{
			name:    "negative output rejected",
			meta:    map[string]model.ChannelModelMeta{"gpt-a": {MaxOutputTokens: -1}},
			wantErr: "max_output_tokens must be non-negative",
		},
		{
			name:    "capability too long",
			meta:    map[string]model.ChannelModelMeta{"gpt-a": {Capabilities: []string{strings.Repeat("x", maxModelCapabilityLength+1)}}},
			wantErr: "exceeds",
		},
		{
			name:    "too many capabilities",
			meta:    map[string]model.ChannelModelMeta{"gpt-a": {Capabilities: manyCapabilities(maxModelCapabilities + 1)}},
			wantErr: "too many capabilities",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			detail := baseChannelDetailForMeta("meta-invalid", "gpt-a")
			detail.ModelMeta = tc.meta
			if err := normalizeChannelDetail(detail); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("normalizeChannelDetail error = %v, want contains %q", err, tc.wantErr)
			}
		})
	}

	detail := baseChannelDetailForMeta("meta-normalize", " gpt-a ")
	detail.ModelMeta = map[string]model.ChannelModelMeta{
		" gpt-a ": {
			MaxContextTokens: 128000,
			MaxOutputTokens:  4096,
			Capabilities:     []string{" Vision ", "TOOLS", "vision", "", "  "},
		},
	}
	if err := normalizeChannelDetail(detail); err != nil {
		t.Fatalf("normalizeChannelDetail valid meta failed: %v", err)
	}
	if detail.Models[0] != "gpt-a" {
		t.Fatalf("model name not trimmed: %q", detail.Models[0])
	}
	entry, ok := detail.ModelMeta["gpt-a"]
	if !ok || len(detail.ModelMeta) != 1 {
		t.Fatalf("model meta not keyed by trimmed model name: %+v", detail.ModelMeta)
	}
	if entry.MaxContextTokens != 128000 || entry.MaxOutputTokens != 4096 {
		t.Fatalf("model meta values changed: %+v", entry)
	}
	if len(entry.Capabilities) != 2 || entry.Capabilities[0] != "vision" || entry.Capabilities[1] != "tools" {
		t.Fatalf("capabilities not normalized: %+v", entry.Capabilities)
	}

	nilDetail := baseChannelDetailForMeta("meta-nil", "gpt-a")
	if err := normalizeChannelDetail(nilDetail); err != nil {
		t.Fatalf("normalize nil meta failed: %v", err)
	}
	if nilDetail.ModelMeta != nil {
		t.Fatalf("nil ModelMeta should stay nil: %#v", nilDetail.ModelMeta)
	}

	emptyDetail := baseChannelDetailForMeta("meta-empty", "gpt-a")
	emptyDetail.ModelMeta = map[string]model.ChannelModelMeta{}
	if err := normalizeChannelDetail(emptyDetail); err != nil {
		t.Fatalf("normalize empty meta failed: %v", err)
	}
	if emptyDetail.ModelMeta == nil || len(emptyDetail.ModelMeta) != 0 {
		t.Fatalf("empty non-nil ModelMeta should stay non-nil: %#v", emptyDetail.ModelMeta)
	}
}

func manyCapabilities(count int) []string {
	values := make([]string, 0, count)
	for i := 0; i < count; i++ {
		values = append(values, "cap-"+string(rune('a'+i%26))+"-"+strings.Repeat("x", i/26+1))
	}
	return values
}

func findChannelModelStats(t *testing.T, channelID int, modelName string) model.ChannelModelStats {
	t.Helper()
	for _, stats := range ChannelStatsList() {
		if stats.ChannelID != channelID {
			continue
		}
		for _, modelStats := range stats.Models {
			if modelStats.ModelName == modelName {
				return modelStats
			}
		}
	}
	t.Fatalf("channel %d model %q stats not found", channelID, modelName)
	return model.ChannelModelStats{}
}

func TestChannelModelMetaLifecycleAndBackwardCompatibility(t *testing.T) {
	ensureChannelTestDB(t)
	ctx := context.Background()

	detail := baseChannelDetailForMeta("meta-lifecycle-channel", "gpt-meta-a", "gpt-meta-b")
	detail.ModelMeta = map[string]model.ChannelModelMeta{
		"gpt-meta-a": {
			MaxContextTokens: 128000,
			MaxOutputTokens:  8192,
			Capabilities:     []string{"Vision", "tools", "vision"},
		},
	}
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate with metadata failed: %v", err)
	}
	if len(created.ModelMeta) != 1 {
		t.Fatalf("created model_meta = %+v, want only gpt-meta-a", created.ModelMeta)
	}
	createdMeta, ok := created.ModelMeta["gpt-meta-a"]
	if !ok || createdMeta.MaxContextTokens != 128000 || createdMeta.MaxOutputTokens != 8192 ||
		len(createdMeta.Capabilities) != 2 || createdMeta.Capabilities[0] != "vision" || createdMeta.Capabilities[1] != "tools" {
		t.Fatalf("created metadata mismatch: %+v", created.ModelMeta)
	}
	if _, ok := created.ModelMeta["gpt-meta-b"]; ok {
		t.Fatalf("model without metadata should not appear in read model_meta: %+v", created.ModelMeta)
	}
	statsA := findChannelModelStats(t, created.ID, "gpt-meta-a")
	if statsA.MaxContextTokens != 128000 || statsA.MaxOutputTokens != 8192 ||
		len(statsA.Capabilities) != 2 || statsA.Capabilities[0] != "vision" {
		t.Fatalf("ChannelStatsList metadata mismatch: %+v", statsA)
	}

	// 从数据库重新加载缓存, 验证 GORM serializer 确实把元数据落库并读回。
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache failed: %v", err)
	}
	reloaded, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet failed: %v", err)
	}
	if reloaded.ModelMeta["gpt-meta-a"].MaxContextTokens != 128000 ||
		len(reloaded.ModelMeta["gpt-meta-a"].Capabilities) != 2 {
		t.Fatalf("metadata not persisted: %+v", reloaded.ModelMeta)
	}

	// 模拟旧客户端提交: ModelMeta 为 nil 时已有模型的元数据与统计、主键都应保留。
	statsA = findChannelModelStats(t, created.ID, "gpt-meta-a")
	if err := ChannelModelStatsUpdate(statsA.ModelID, model.StatsMetrics{InputToken: 17, RequestSuccess: 2}); err != nil {
		t.Fatalf("ChannelModelStatsUpdate failed: %v", err)
	}
	updateDetail := reloaded
	updateDetail.ModelMeta = nil
	updated, err := ChannelUpdate(&updateDetail, ctx)
	if err != nil {
		t.Fatalf("ChannelUpdate with nil ModelMeta failed: %v", err)
	}
	if updated.ModelMeta["gpt-meta-a"].MaxContextTokens != 128000 ||
		len(updated.ModelMeta["gpt-meta-a"].Capabilities) != 2 {
		t.Fatalf("nil ModelMeta should preserve existing metadata: %+v", updated.ModelMeta)
	}
	statsAfter := findChannelModelStats(t, created.ID, "gpt-meta-a")
	if statsAfter.ModelID != statsA.ModelID || statsAfter.InputToken != 17 || statsAfter.RequestSuccess != 2 {
		t.Fatalf("channel model stats/id not preserved across update: before=%+v after=%+v", statsA, statsAfter)
	}

	// 携带元数据表: 显式零值清空 gpt-meta-a, 新增 gpt-meta-c 写入元数据, 未列出的旧模型保持清空。
	updateDetail = *updated
	updateDetail.Models = append(updateDetail.Models, "gpt-meta-c")
	updateDetail.Grants = append(updateDetail.Grants, model.ChannelGrantConfig{
		ModelName: "gpt-meta-c", KeyName: "default", Protocols: model.ProtocolOpenAIResponse,
	})
	updateDetail.ModelMeta = map[string]model.ChannelModelMeta{
		"gpt-meta-a": {},
		"gpt-meta-c": {MaxContextTokens: 32000, Capabilities: []string{"Reasoning"}},
	}
	updated, err = ChannelUpdate(&updateDetail, ctx)
	if err != nil {
		t.Fatalf("ChannelUpdate metadata map failed: %v", err)
	}
	if _, ok := updated.ModelMeta["gpt-meta-a"]; ok {
		t.Fatalf("explicit zero entry should clear gpt-meta-a metadata: %+v", updated.ModelMeta)
	}
	if len(updated.ModelMeta) != 1 {
		t.Fatalf("updated model_meta = %+v, want only gpt-meta-c", updated.ModelMeta)
	}
	metaC := updated.ModelMeta["gpt-meta-c"]
	if metaC.MaxContextTokens != 32000 || metaC.MaxOutputTokens != 0 ||
		len(metaC.Capabilities) != 1 || metaC.Capabilities[0] != "reasoning" {
		t.Fatalf("gpt-meta-c metadata mismatch: %+v", metaC)
	}
	if metaC.Capabilities == nil {
		t.Fatalf("empty capabilities should still serialize as array on read")
	}

	// 再提交 nil, 验证先前的元数据修改已落库且继续保留。
	updateDetail = *updated
	updateDetail.ModelMeta = nil
	updated, err = ChannelUpdate(&updateDetail, ctx)
	if err != nil {
		t.Fatalf("second nil ModelMeta update failed: %v", err)
	}
	if updated.ModelMeta["gpt-meta-c"].MaxContextTokens != 32000 ||
		len(updated.ModelMeta["gpt-meta-c"].Capabilities) != 1 {
		t.Fatalf("updated metadata not preserved by nil update: %+v", updated.ModelMeta)
	}

	// 显式空对象清空全部元数据; 读取侧因全部为空而省略字段(nil)。
	updateDetail = *updated
	updateDetail.ModelMeta = map[string]model.ChannelModelMeta{}
	updated, err = ChannelUpdate(&updateDetail, ctx)
	if err != nil {
		t.Fatalf("empty ModelMeta update failed: %v", err)
	}
	if len(updated.ModelMeta) != 0 {
		t.Fatalf("empty ModelMeta should clear all metadata: %+v", updated.ModelMeta)
	}
	statsCleared := findChannelModelStats(t, created.ID, "gpt-meta-c")
	if statsCleared.MaxContextTokens != 0 || len(statsCleared.Capabilities) != 0 {
		t.Fatalf("cleared metadata still present in stats DTO: %+v", statsCleared)
	}
	// 旧模型 gpt-meta-b 在多次更新后仍然存在。
	findChannelModelStats(t, created.ID, "gpt-meta-b")
}

func TestGroupItemAndGrantCandidateModelMeta(t *testing.T) {
	ensureChannelTestDB(t)
	ctx := context.Background()

	channelName := "meta-group-channel"
	modelName := "gpt-meta-group"
	detail := baseChannelDetailForMeta(channelName, modelName)
	detail.ModelMeta = map[string]model.ChannelModelMeta{
		modelName: {MaxContextTokens: 200000, MaxOutputTokens: 16000, Capabilities: []string{"Tools", "Vision"}},
	}
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate failed: %v", err)
	}

	var grantID int
	for _, candidate := range ChannelGrantCandidates() {
		if candidate.ChannelID != created.ID || candidate.ModelName != modelName || candidate.KeyName != "default" {
			continue
		}
		grantID = candidate.ID
		if candidate.MaxContextTokens != 200000 || candidate.MaxOutputTokens != 16000 ||
			len(candidate.Capabilities) != 2 || candidate.Capabilities[0] != "tools" || candidate.Capabilities[1] != "vision" {
			t.Fatalf("grant candidate metadata mismatch: %+v", candidate)
		}
	}
	if grantID == 0 {
		t.Fatalf("grant candidate not found")
	}

	group, err := GroupCreate(&model.GroupCreateRequest{
		Name:  "meta-group-" + channelName,
		Mode:  model.GroupModeManual,
		Items: []model.GroupItemInput{{ChannelGrantID: grantID}},
	}, ctx)
	if err != nil {
		t.Fatalf("GroupCreate failed: %v", err)
	}
	if len(group.Items) != 1 {
		t.Fatalf("group items = %d, want 1", len(group.Items))
	}
	item := group.Items[0]
	if item.MaxContextTokens != 200000 || item.MaxOutputTokens != 16000 ||
		len(item.Capabilities) != 2 || item.Capabilities[0] != "tools" || item.Capabilities[1] != "vision" {
		t.Fatalf("group create item metadata mismatch: %+v", item)
	}
	got, err := GroupGet(group.ID)
	if err != nil {
		t.Fatalf("GroupGet failed: %v", err)
	}
	if len(got.Items) != 1 || got.Items[0].MaxContextTokens != 200000 ||
		got.Items[0].MaxOutputTokens != 16000 || len(got.Items[0].Capabilities) != 2 {
		t.Fatalf("group get item metadata mismatch: %+v", got.Items)
	}
	foundInList := false
	for _, listed := range GroupList() {
		if listed.ID != group.ID || len(listed.Items) != 1 {
			continue
		}
		foundInList = true
		if listed.Items[0].MaxContextTokens != 200000 || len(listed.Items[0].Capabilities) != 2 {
			t.Fatalf("group list item metadata mismatch: %+v", listed.Items[0])
		}
	}
	if !foundInList {
		t.Fatalf("group %d not found in GroupList", group.ID)
	}

	// 更新渠道元数据后, 分组快照按模型缓存现值重新补齐, 无需重建分组。
	updatedDetail := *created
	updatedDetail.ModelMeta = map[string]model.ChannelModelMeta{
		modelName: {MaxContextTokens: 64000, Capabilities: []string{"reasoning"}},
	}
	if _, err := ChannelUpdate(&updatedDetail, ctx); err != nil {
		t.Fatalf("ChannelUpdate metadata failed: %v", err)
	}
	got, err = GroupGet(group.ID)
	if err != nil {
		t.Fatalf("GroupGet after channel update failed: %v", err)
	}
	if got.Items[0].MaxContextTokens != 64000 || got.Items[0].MaxOutputTokens != 0 ||
		len(got.Items[0].Capabilities) != 1 || got.Items[0].Capabilities[0] != "reasoning" {
		t.Fatalf("group snapshot did not refresh metadata: %+v", got.Items[0])
	}
}
