package extraction

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/intelligence"
)

type fakeSemantic struct {
	got  intelligence.SemanticQuery
	hits []intelligence.SemanticHit
	err  error
}

func (f *fakeSemantic) Search(_ context.Context, _ string, q intelligence.SemanticQuery) ([]intelligence.SemanticHit, error) {
	f.got = q
	return f.hits, f.err
}

func semanticGet(t *testing.T, h *Handler, query string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/search?"+query, nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{ID: "user:a", UserID: "a"}))
	rec := httptest.NewRecorder()
	h.search(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestSemanticSearchMode(t *testing.T) {
	title := "Simple Country Bread"
	hits := make([]intelligence.SemanticHit, 3)
	for i := range hits {
		hits[i] = intelligence.SemanticHit{JobID: "j", SourceID: string(rune('a' + i)), URL: "http://x/", Title: &title,
			SourceType: "html", Snippet: "bake the bread", Score: 0.9 - float64(i)/10, Extracted: time.Now(),
			CharStart: 10, CharEnd: 400}
	}
	fs := &fakeSemantic{hits: hits}
	h := &Handler{Semantic: fs}
	code, out := semanticGet(t, h, "q=how+to+bake+bread&mode=semantic&limit=2&source_type=html")
	if code != 200 || out["mode"] != "semantic" {
		t.Fatalf("%d %v", code, out)
	}
	data := out["data"].([]any)
	first := data[0].(map[string]any)
	if len(data) != 2 || first["rank"].(float64) < 0.89 || first["match"].(map[string]any)["char_end"].(float64) != 400 {
		t.Errorf("hits %v", data)
	}
	if fs.got.Limit != 3 || fs.got.SourceType != "html" || fs.got.Text != "how to bake bread" {
		t.Errorf("query passed down %+v", fs.got)
	}
	if out["page"].(map[string]any)["next_cursor"] == nil {
		t.Error("more results: expected a next cursor")
	}

	if code, _ := semanticGet(t, h, "q=bread&mode=fuzzy"); code != 400 {
		t.Errorf("bad mode: %d", code)
	}
	if code, _ := semanticGet(t, h, "q=x&mode=semantic"); code != 400 {
		t.Errorf("short query: %d", code)
	}
	if code, out := semanticGet(t, &Handler{}, "q=bread&mode=semantic"); code != 503 {
		t.Errorf("not configured: %d %v", code, out)
	}
	down := &Handler{Semantic: &fakeSemantic{err: intelligence.ErrEmbedUnavailable}}
	if code, _ := semanticGet(t, down, "q=bread&mode=semantic"); code != 503 {
		t.Errorf("embedder down: %d", code)
	}
}

func TestSemanticSearchSkipsGlobalTimeout(t *testing.T) {
	sem := httptest.NewRequest(http.MethodGet, "/v1/search?q=bread&mode=semantic", nil)
	text := httptest.NewRequest(http.MethodGet, "/v1/search?q=bread", nil)
	if !IsArtifactRequest(sem) || IsArtifactRequest(text) {
		t.Error("only semantic searches manage their own timeout")
	}
}
