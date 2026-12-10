package contract

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	jobID    = "0a1b2c3d-0000-4000-8000-000000000001"
	sourceID = "0a1b2c3d-0000-4000-8000-000000000002"
	runID    = "0a1b2c3d-0000-4000-8000-000000000003"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMessagesValidateAgainstSchemas(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	req := NewRequest(jobID, sourceID, "batch-1", "rid", now)
	if err := Validate(SchemaRequest, mustJSON(t, req)); err != nil {
		t.Fatalf("request: %v", err)
	}
	if NewRequest(jobID, sourceID, "batch-1", "", now).MessageID != req.MessageID {
		t.Error("message ID must depend only on source and batch")
	}
	if NewRequest(jobID, sourceID, "batch-2", "", now).MessageID == req.MessageID {
		t.Error("a new batch must be a new message")
	}

	ev := RunEvent{SchemaVersion: 1, MessageType: TypeRunFailed, MessageID: MessageID(runID, "3", TypeRunFailed),
		ProducedAt: now, JobID: jobID, SourceID: sourceID, RunID: runID, Feature: FeatureSummary, Status: RunFailed,
		Attempts: 3, Provider: "ollama", Model: "llama3.2:3b",
		Error: &RunError{Code: "invalid_model_output", Class: "permanent", Message: "x"}}
	if err := Validate(SchemaRunEvent, mustJSON(t, ev)); err != nil {
		t.Fatalf("run event: %v", err)
	}
	ev.Feature = "translation"
	if Validate(SchemaRunEvent, mustJSON(t, ev)) == nil {
		t.Error("unknown feature accepted")
	}

	opts := Options{Version: OptionsVersion, Features: []string{FeatureSummary, FeatureKeywords}}
	if err := Validate(SchemaOptions, mustJSON(t, opts)); err != nil {
		t.Fatalf("options: %v", err)
	}
}

func TestMergeAndSchemaHash(t *testing.T) {
	a := Options{Version: 1, Features: []string{FeatureSummary}}
	m := a.Merge(Options{Features: []string{FeatureKeywords, FeatureSummary}})
	if !slices.Equal(m.Features, []string{FeatureSummary, FeatureKeywords}) {
		t.Errorf("merge: %v", m.Features)
	}
	h1, err := SchemaHash(json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := SchemaHash(json.RawMessage(`{ "properties": {"a": {"type": "string"}}, "type": "object" }`))
	if h1 != h2 {
		t.Errorf("hash depends on formatting: %s vs %s", h1, h2)
	}
}

// The feature list in Go, the schemas and the migration must agree.
func TestFeatureListsAgree(t *testing.T) {
	b, err := schemaFS.ReadFile("schemas/v1/run_event.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Defs struct {
			Feature struct {
				Enum []string `json:"enum"`
			} `json:"feature"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Defs.Feature.Enum, Features) {
		t.Errorf("schema features %v != Go %v", s.Defs.Feature.Enum, Features)
	}
	mig, err := os.ReadFile("../../../stream-processor/internal/store/migrations/0007_intelligence.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range Features {
		if !strings.Contains(string(mig), "'"+f+"'") {
			t.Errorf("migration does not allow feature %q", f)
		}
	}
}
