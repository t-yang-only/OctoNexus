package accounttest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type capabilityGradingVector struct {
	CaseID   string          `json:"case_id"`
	Name     string          `json:"name"`
	Reply    string          `json:"reply"`
	Expected json.RawMessage `json:"expected"`
}

func TestCapabilityCatalog(t *testing.T) {
	catalog, err := CapabilityCatalogData()
	if err != nil {
		t.Fatalf("catalog load failed: %v", err)
	}
	if catalog.Schema != "octonexus-capability-catalog-v1" {
		t.Fatalf("unexpected schema %q", catalog.Schema)
	}
	if len(catalog.Cases) != 19 || len(catalog.FullCaseIDs) != 16 || len(catalog.DefaultCaseIDs) != 8 || len(catalog.ManualCaseIDs) != 3 {
		t.Fatalf("unexpected catalog counts: cases=%d full=%d default=%d manual=%d",
			len(catalog.Cases), len(catalog.FullCaseIDs), len(catalog.DefaultCaseIDs), len(catalog.ManualCaseIDs))
	}
	if catalog.DeliveryInstructions == "" {
		t.Fatalf("delivery instructions missing")
	}
	entry, ok := CapabilityCaseByID("ifeval1075")
	if !ok || entry.Suite != "IFEval" || entry.GraderVersion != "cockpit-strict-v1" || len(entry.Rules) != 1 || entry.Rules[0].Kind != "json" {
		t.Fatalf("unexpected ifeval1075 entry: %+v", entry)
	}
	if !entry.Selectable || !entry.Legacy {
		t.Fatalf("expected ifeval1075 selectable legacy case")
	}
	legacy, ok := CapabilityCaseByID("ifeval102")
	if !ok || legacy.Selectable || !legacy.Legacy {
		t.Fatalf("expected ifeval102 non-selectable legacy case")
	}
	mathCase, ok := CapabilityCaseByID("cockpitMathExactV1")
	if !ok || mathCase.Suite != "Cockpit" || len(mathCase.Rules) != 1 || mathCase.Rules[0].Kind != "jsonFields" || len(mathCase.Rules[0].Fields) == 0 {
		t.Fatalf("unexpected cockpitMathExactV1 entry: %+v", mathCase)
	}
	manual, ok := CapabilityCaseByID("custom")
	if !ok || !IsManualCapabilityCase(manual) || !manual.Custom {
		t.Fatalf("unexpected custom entry: %+v", manual)
	}
}

func TestCapabilityGraderMatchesCockpitVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "capability_grading_vectors.json"))
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var vectors []capabilityGradingVector
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode vectors: %v", err)
	}
	if len(vectors) < 70 {
		t.Fatalf("expected full grading vector set, got %d", len(vectors))
	}
	for _, vector := range vectors {
		entry, ok := CapabilityCaseByID(vector.CaseID)
		if !ok {
			t.Fatalf("unknown case %q", vector.CaseID)
		}
		got := GradeCapabilityReply(entry, vector.Reply)
		if got == nil {
			t.Fatalf("%s/%s: nil score", vector.CaseID, vector.Name)
		}
		gotBytes, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("marshal score: %v", err)
		}
		var gotAny any
		var wantAny any
		if err := json.Unmarshal(gotBytes, &gotAny); err != nil {
			t.Fatalf("unmarshal got: %v", err)
		}
		if err := json.Unmarshal(vector.Expected, &wantAny); err != nil {
			t.Fatalf("unmarshal expected: %v", err)
		}
		if !reflect.DeepEqual(gotAny, wantAny) {
			t.Fatalf("%s/%s mismatch:\n got=%s\nwant=%s", vector.CaseID, vector.Name, gotBytes, vector.Expected)
		}
	}
}

func TestCapabilityGraderTooLongAndManual(t *testing.T) {
	entry, _ := CapabilityCaseByID("ifeval1075")
	score := GradeCapabilityReply(entry, strings.Repeat("x", CapabilityGradingMaxChars+1))
	if score == nil || score.Status != "tooLong" || score.Format != nil || score.Answer != nil || score.Total != 0 || len(score.Checks) != 0 {
		t.Fatalf("unexpected tooLong score: %+v", score)
	}
	manual, _ := CapabilityCaseByID("candy")
	if got := GradeCapabilityReply(manual, "21 candies"); got != nil {
		t.Fatalf("manual case must not be graded: %+v", got)
	}
}

func TestCapabilityHistoryRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OCTONEXUS_CAPABILITY_HISTORY", filepath.Join(dir, "capability.json"))
	result := CapabilityResult{
		ID: "result-1", BatchID: "batch-1", ChannelID: 1, ChannelName: "channel", KeyName: "default",
		Model: "gpt-test", CaseIDs: []string{"ifeval1075"}, Status: "completed",
		StartedAt: "2026-12-22T00:00:00Z", FinishedAt: "2026-12-22T00:00:01Z", DurationMS: 1000,
		Aggregate: CapabilityAggregate{TotalCases: 1, Categories: []CapabilityCategory{}},
		Cases:     []CapabilityCaseResult{{CaseID: "ifeval1075", Suite: "IFEval", Graded: true, Status: "completed"}},
	}
	if err := AppendCapabilityHistory(result); err != nil {
		t.Fatalf("append history: %v", err)
	}
	history := ListCapabilityHistory()
	if len(history.Batches) != 1 || history.Batches[0].ID != "batch-1" || len(history.Batches[0].Items) != 1 {
		t.Fatalf("unexpected history: %+v", history)
	}
	if len(history.Batches[0].CaseIDs) != 1 || history.Batches[0].CaseIDs[0] != "ifeval1075" {
		t.Fatalf("case ids missing: %+v", history.Batches[0])
	}
	if err := DeleteCapabilityHistoryBatch("batch-1"); err != nil {
		t.Fatalf("delete batch: %v", err)
	}
	if len(ListCapabilityHistory().Batches) != 0 {
		t.Fatalf("batch was not removed")
	}
	if err := AppendCapabilityHistory(result); err != nil {
		t.Fatalf("append history again: %v", err)
	}
	if err := ClearCapabilityHistory(); err != nil {
		t.Fatalf("clear history: %v", err)
	}
	if len(ListCapabilityHistory().Batches) != 0 {
		t.Fatalf("history was not cleared")
	}
}
