package intelligence

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidateUserSchema(t *testing.T) {
	ok := `{"type":"object","required":["author"],"properties":{
		"author":{"type":"string","description":"who wrote it"},
		"servings":{"type":"integer"},
		"tags":{"type":"array","items":{"type":"string"},"maxItems":10},
		"level":{"enum":["easy","hard"]},
		"offer":{"type":"object","additionalProperties":false,"properties":{"price":{"type":"number"}}}}}`
	if canon, problems := ValidateUserSchema(json.RawMessage(ok)); canon == nil || len(problems) != 0 {
		t.Fatalf("valid schema rejected: %v", problems)
	}
	deep := `{"type":"string"}`
	for i := 0; i < 6; i++ {
		deep = `{"type":"object","properties":{"x":` + deep + `}}`
	}
	many := make([]string, 51)
	for i := range many {
		many[i] = `"p` + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `":{"type":"string"}`
	}
	cases := map[string]string{
		"root array":       `{"type":"array","items":{"type":"string"}}`,
		"not json":         `{"type":`,
		"$ref":             `{"type":"object","properties":{"a":{"$ref":"#/defs/a"}}}`,
		"anyOf":            `{"type":"object","properties":{"a":{"anyOf":[{"type":"string"}]}}}`,
		"bad type":         `{"type":"object","properties":{"a":{"type":"date"}}}`,
		"type list":        `{"type":"object","properties":{"a":{"type":["string","null"]}}}`,
		"bad name":         `{"type":"object","properties":{"a b":{"type":"string"}}}`,
		"unknown required": `{"type":"object","properties":{"a":{"type":"string"}},"required":["b"]}`,
		"empty object":     `{"type":"object","properties":{}}`,
		"array no items":   `{"type":"object","properties":{"a":{"type":"array"}}}`,
		"additional true":  `{"type":"object","additionalProperties":true,"properties":{"a":{"type":"string"}}}`,
		"enum objects":     `{"type":"object","properties":{"a":{"enum":[{"x":1}]}}}`,
		"too deep":         deep,
		"too many":         `{"type":"object","properties":{` + strings.Join(many, ",") + `}}`,
		"too big":          `{"type":"object","properties":{"a":{"type":"string","description":"` + strings.Repeat("x", MaxSchemaBytes) + `"}}}`,
	}
	for name, raw := range cases {
		if canon, problems := ValidateUserSchema(json.RawMessage(raw)); canon != nil || len(problems) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

type fakeEmbedder struct {
	qv  *QueryVector
	err error
}

func (f *fakeEmbedder) EmbedQuery(context.Context, string) (*QueryVector, error) { return f.qv, f.err }

type fakeVectors struct {
	got  SemanticQuery
	qv   *QueryVector
	hits []SemanticHit
}

func (f *fakeVectors) NearestSources(_ context.Context, _ string, qv *QueryVector, q SemanticQuery) ([]SemanticHit, error) {
	f.got, f.qv = q, qv
	return f.hits, nil
}

func TestSemanticSearchEmbedsThenSearches(t *testing.T) {
	long := strings.Repeat("bread dough flour ", 40)
	vs := &fakeVectors{hits: []SemanticHit{{SourceID: "s1", Snippet: long, Score: 0.82}}}
	s := &Semantic{Embedder: &fakeEmbedder{qv: &QueryVector{Model: "m", Version: "v", Vector: []float32{0.1}}}, Store: vs}
	hits, err := s.Search(context.Background(), "user:a", SemanticQuery{Text: "bread", Limit: 5})
	if err != nil || len(hits) != 1 || vs.qv.Model != "m" || vs.got.Limit != 5 {
		t.Fatalf("search: %v %+v", err, hits)
	}
	if n := len([]rune(hits[0].Snippet)); n > 301 || !strings.HasSuffix(hits[0].Snippet, "…") {
		t.Errorf("snippet not shortened: %d", n)
	}
	down := &Semantic{Embedder: &fakeEmbedder{err: ErrEmbedUnavailable}, Store: vs}
	if _, err := down.Search(context.Background(), "user:a", SemanticQuery{Text: "x"}); !errors.Is(err, ErrEmbedUnavailable) {
		t.Errorf("embedder down: %v", err)
	}
	var nilSem *Semantic
	if _, err := nilSem.Search(context.Background(), "user:a", SemanticQuery{}); !errors.Is(err, ErrEmbedUnavailable) {
		t.Errorf("not configured: %v", err)
	}
}

func TestEmbedClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case r.URL.Path != "/internal/embed" || r.Method != http.MethodPost:
			w.WriteHeader(404)
		case body["text"] == "down":
			w.WriteHeader(503)
		case body["text"] == "slow":
			time.Sleep(300 * time.Millisecond)
		case body["text"] == "garbage":
			_, _ = w.Write([]byte(`{"vector":[]}`))
		default:
			_, _ = w.Write([]byte(`{"model":"nomic-embed-text","version":"chunks-2000-250/v1","dim":2,"vector":[0.5,-0.25],"min_score":null}`))
		}
	}))
	defer srv.Close()
	c := &EmbedClient{URL: srv.URL + "/", Timeout: 100 * time.Millisecond}
	qv, err := c.EmbedQuery(context.Background(), "bread")
	if err != nil || qv.Model != "nomic-embed-text" || len(qv.Vector) != 2 || qv.Vector[1] != -0.25 || qv.MinScore != 0 {
		t.Fatalf("embed: %v %+v", err, qv)
	}
	for _, text := range []string{"down", "slow", "garbage"} {
		if _, err := c.EmbedQuery(context.Background(), text); !errors.Is(err, ErrEmbedUnavailable) {
			t.Errorf("%s: %v", text, err)
		}
	}
	if _, err := (&EmbedClient{URL: "http://127.0.0.1:1", Timeout: time.Second}).EmbedQuery(context.Background(), "x"); !errors.Is(err, ErrEmbedUnavailable) {
		t.Errorf("unreachable: %v", err)
	}
	if got := vectorLiteral([]float32{0.5, -0.25, 1e-8}); got != "[0.5,-0.25,1e-08]" {
		t.Errorf("vector literal %s", got)
	}
}
