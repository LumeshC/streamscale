package e2e_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/analytics-api/internal/intelligence"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	intelcontract "github.com/LumeshC/streamscale/pkg/intelligence/contract"
	"github.com/segmentio/kafka-go"
)

// aiPub adapts the extraction publisher for AI requests (as analytics-api's main does).
type aiPub struct{ p extraction.Publisher }

func (a aiPub) Publish(ctx context.Context, msgs []intelligence.Message) error {
	out := make([]extraction.Outgoing, len(msgs))
	for i, m := range msgs {
		out[i] = extraction.Outgoing{Topic: m.Topic, Key: m.Key, Value: m.Value, Headers: m.Headers}
	}
	return a.p.Publish(ctx, out)
}

var allFeatures = []string{"summary", "entities", "classification", "topics", "keywords"}

// waitAI polls GET …/ai until want runs are terminal (succeeded/failed/skipped).
func (s *session) waitAI(t *testing.T, jobID string, want int) map[string]any {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		code, m := s.json(t, "GET", "/v1/extractions/"+jobID+"/ai", nil)
		if code != 200 {
			t.Fatalf("GET ai: %d %v", code, m)
		}
		tot, _ := m["totals"].(map[string]any)
		done := 0
		for _, k := range []string{"succeeded", "failed", "skipped"} {
			if v, ok := tot[k].(float64); ok {
				done += int(v)
			}
		}
		if done >= want {
			return m
		}
		if time.Now().After(deadline) {
			t.Fatalf("AI runs not finished (%d/%d): %v", done, want, tot)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (e *xenv) aiRuns(t *testing.T, ctx context.Context, jobID string) int {
	var n int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM ai_runs WHERE job_id = $1`, jobID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func phase9Subtests(t *testing.T, ctx context.Context, e *xenv) {
	fx := "http://" + fixHost
	for _, email := range []string{"carol@example.com", "dave@example.com"} {
		if _, err := e.auth.CreateUser(ctx, email, userPassword, "user"); err != nil {
			t.Fatalf("create user: %v", err)
		}
	}

	t.Run("phase 9: AI enrichment is asynchronous, idempotent and separate from extraction", func(t *testing.T) {
		carol, dave := e.login(t, "carol@example.com"), e.login(t, "dave@example.com")

		// 1. Opt-in at submission: every feature runs once per source, after extraction.
		code, job := carol.json(t, "POST", "/v1/extractions", map[string]any{
			"urls": []string{fx + "/fixtures/news.html?u=carol"},
			"ai":   map[string]any{"features": allFeatures},
		})
		if code != 202 {
			t.Fatalf("submit %d %v", code, job)
		}
		jobID := job["job_id"].(string)
		if ai, _ := job["ai"].(map[string]any); ai == nil || len(ai["features"].([]any)) != 5 {
			t.Errorf("job view ai %v", job["ai"])
		}
		j := carol.waitTerminal(t, jobID)
		if j["status"] != "succeeded" {
			t.Fatalf("extraction status %v (AI must not affect it)", j["status"])
		}
		st := carol.waitAI(t, jobID, 5)
		src := st["sources"].([]any)[0].(map[string]any)
		srcID := src["source_id"].(string)
		feats := src["features"].(map[string]any)
		for _, f := range allFeatures {
			run, ok := feats[f].(map[string]any)
			if !ok || run["status"] != "succeeded" || run["output"] == nil {
				t.Errorf("%s run: %v", f, feats[f])
			}
		}

		// Entity evidence points at the real extracted text.
		_, res := carol.json(t, "GET", "/v1/extractions/"+jobID+"/sources/"+srcID+"/result", nil)
		text, _ := res["extracted_text"].(string)
		ents := feats["entities"].(map[string]any)["output"].(map[string]any)["entities"].([]any)
		if len(ents) == 0 {
			t.Error("no entities from the news fixture")
		}
		runes := []rune(text)
		for _, x := range ents {
			for _, ev := range x.(map[string]any)["evidence"].([]any) {
				m := ev.(map[string]any)
				s, en := int(m["start"].(float64)), int(m["end"].(float64))
				if en > len(runes) || string(runes[s:en]) != m["quote"] {
					t.Errorf("evidence %v does not match the text", m)
				}
			}
		}
		if kw := feats["keywords"].(map[string]any)["output"].(map[string]any)["keywords"].([]any); len(kw) == 0 {
			t.Error("no keywords")
		}

		// Terminal events were published, one per run.
		events := 0
		for _, m := range readTopic(t, e.brokers, intelcontract.TopicEvents, 3) {
			if err := intelcontract.Validate(intelcontract.SchemaRunEvent, m.Value); err != nil {
				t.Errorf("event invalid: %v", err)
			}
			var ev struct {
				JobID string `json:"job_id"`
			}
			_ = json.Unmarshal(m.Value, &ev)
			if ev.JobID == jobID {
				events++
			}
		}
		if events != 5 {
			t.Errorf("%d run events for the job, want 5", events)
		}

		// 2. Duplicate trigger: re-deliver the extraction.processed event. No new runs.
		var processed []byte
		for _, m := range readTopic(t, e.brokers, contract.TopicProcessed, 3) {
			var p struct {
				SourceID string `json:"source_id"`
			}
			_ = json.Unmarshal(m.Value, &p)
			if p.SourceID == srcID {
				processed = m.Value
			}
		}
		kw := &kafka.Writer{Addr: kafka.TCP(e.brokers...), Topic: contract.TopicProcessed, RequiredAcks: kafka.RequireAll}
		if err := kw.WriteMessages(ctx, kafka.Message{Key: []byte(srcID), Value: processed}); err != nil {
			t.Fatal(err)
		}
		_ = kw.Close()

		// 3. A job without AI gets no runs; requesting AI later runs it for finished sources.
		code, plain := carol.json(t, "POST", "/v1/extractions", map[string]any{"urls": []string{fx + "/fixtures/news.html?u=carol-later"}})
		if code != 202 {
			t.Fatalf("submit plain %d", code)
		}
		plainID := plain["job_id"].(string)
		carol.waitTerminal(t, plainID)
		time.Sleep(2 * time.Second)
		if n := e.aiRuns(t, ctx, plainID); n != 0 {
			t.Errorf("job without ai has %d runs", n)
		}
		code, req := carol.json(t, "POST", "/v1/extractions/"+plainID+"/ai", map[string]any{"features": []string{"summary", "keywords"}})
		if code != 202 || req["requested_sources"].(float64) != 1 {
			t.Fatalf("request ai %d %v", code, req)
		}
		carol.waitAI(t, plainID, 2)
		// Repeating the request is idempotent: same runs, no new model work.
		if code, _ := carol.json(t, "POST", "/v1/extractions/"+plainID+"/ai", map[string]any{"features": []string{"summary"}}); code != 202 {
			t.Errorf("repeat request %d", code)
		}
		time.Sleep(2 * time.Second)
		if n := e.aiRuns(t, ctx, plainID); n != 2 {
			t.Errorf("after repeated request: %d runs, want 2", n)
		}
		if n := e.aiRuns(t, ctx, jobID); n != 5 {
			t.Errorf("after duplicate processed event: %d runs, want 5", n)
		}

		// 4. Validation, ownership, usage.
		if code, _ := carol.json(t, "POST", "/v1/extractions/"+plainID+"/ai", map[string]any{"features": []string{"poetry"}}); code != 400 {
			t.Errorf("unknown feature: %d", code)
		}
		if code, _ := dave.json(t, "GET", "/v1/extractions/"+jobID+"/ai", nil); code != 404 {
			t.Errorf("dave reads carol's AI: %d", code)
		}
		if code, _ := dave.json(t, "POST", "/v1/extractions/"+jobID+"/ai", map[string]any{"features": []string{"summary"}}); code != 404 {
			t.Errorf("dave requests AI on carol's job: %d", code)
		}
		code, one := carol.json(t, "GET", "/v1/extractions/"+jobID+"/sources/"+srcID+"/ai", nil)
		if code != 200 || len(one["features"].(map[string]any)) != 5 {
			t.Errorf("source AI view %d", code)
		}
		code, use := carol.json(t, "GET", "/v1/ai/usage?days=1", nil)
		if code != 200 || use["totals"].(map[string]any)["runs"].(float64) != 7 {
			t.Errorf("usage %d %v", code, use["totals"])
		}

		// 5. A malformed request message goes to intelligence.dlq.
		bad := &kafka.Writer{Addr: kafka.TCP(e.brokers...), Topic: intelcontract.TopicRequests, RequiredAcks: kafka.RequireAll}
		if err := bad.WriteMessages(ctx, kafka.Message{Key: []byte("x"), Value: []byte(`{"message_type":"intelligence.request"}`)}); err != nil {
			t.Fatal(err)
		}
		_ = bad.Close()
		deadline := time.Now().Add(30 * time.Second)
		for len(readTopic(t, e.brokers, intelcontract.TopicDLQ, 3)) == 0 {
			if time.Now().After(deadline) {
				t.Fatal("malformed request not in intelligence.dlq")
			}
			time.Sleep(500 * time.Millisecond)
		}

		// 6. Deleting the job removes its AI rows.
		if code, _ := carol.json(t, "DELETE", "/v1/extractions/"+jobID, nil); code != 202 {
			t.Fatalf("delete %d", code)
		}
		deadline = time.Now().Add(30 * time.Second)
		for e.aiRuns(t, ctx, jobID) != 0 {
			if time.Now().After(deadline) {
				t.Fatalf("AI runs not purged: %d", e.aiRuns(t, ctx, jobID))
			}
			time.Sleep(time.Second)
		}
	})

	t.Run("phase 9.2: schema extraction with grounded fields and semantic search", func(t *testing.T) {
		carol, dave := e.login(t, "carol@example.com"), e.login(t, "dave@example.com")
		schema := map[string]any{
			"type":     "object",
			"required": []string{"author"},
			"properties": map[string]any{
				"author":           map[string]any{"type": "string"},
				"servings":         map[string]any{"type": "integer"},
				"oven_temperature": map[string]any{"type": "number"},
				"vegan":            map[string]any{"type": "boolean"},
				"cuisine":          map[string]any{"type": "string"},
			},
		}
		// Invalid schemas are rejected at submission.
		code, bad := carol.json(t, "POST", "/v1/extractions", map[string]any{
			"urls": []string{fx + "/fixtures/topic-baking.html"},
			"ai":   map[string]any{"features": []string{"structured"}, "schema": map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"$ref": "#/x"}}}},
		})
		if code != 400 {
			t.Fatalf("bad schema accepted: %d %v", code, bad)
		}

		pages := []string{"topic-baking.html", "topic-astronomy.html", "topic-sailing.html"}
		urls := make([]string, len(pages))
		for i, p := range pages {
			urls[i] = fx + "/fixtures/" + p
		}
		code, job := carol.json(t, "POST", "/v1/extractions", map[string]any{
			"urls": urls, "ai": map[string]any{"features": []string{"structured", "embeddings"}, "schema": schema},
		})
		if code != 202 {
			t.Fatalf("submit %d %v", code, job)
		}
		jobID := job["job_id"].(string)
		carol.waitTerminal(t, jobID)
		st := carol.waitAI(t, jobID, 6)
		byURL := map[string]map[string]any{}
		for _, x := range st["sources"].([]any) {
			src := x.(map[string]any)
			byURL[src["url"].(string)] = src["features"].(map[string]any)
		}
		for _, u := range urls {
			for _, f := range []string{"structured", "embeddings"} {
				if r, _ := byURL[u][f].(map[string]any); r == nil || r["status"] != "succeeded" {
					t.Fatalf("%s %s: %v", u, f, byURL[u][f])
				}
			}
		}
		baking := byURL[urls[0]]["structured"].(map[string]any)["output"].(map[string]any)
		data := baking["data"].(map[string]any)
		if data["author"] != "Grace Baker" || data["servings"].(float64) != 8 || data["vegan"] != true {
			t.Errorf("baking data %v", data)
		}
		fields := baking["fields"].(map[string]any)
		if fields["cuisine"].(map[string]any)["status"] != "missing" || baking["schema_valid"] != true {
			t.Errorf("baking fields %v", fields)
		}
		ev := fields["author"].(map[string]any)["evidence"].([]any)[0].(map[string]any)
		if ev["quote"] == "" || ev["end"].(float64) <= ev["start"].(float64) {
			t.Errorf("author evidence %v", ev)
		}
		astro := byURL[urls[1]]["structured"].(map[string]any)["output"].(map[string]any)
		if astro["data"].(map[string]any)["author"] != nil || astro["schema_valid"] != false {
			t.Errorf("astronomy page must not invent an author: %v", astro)
		}
		if n := byURL[urls[2]]["embeddings"].(map[string]any)["output"].(map[string]any)["chunks"].(float64); n < 1 {
			t.Errorf("sailing chunks %v", n)
		}

		// Semantic search ranks the matching page first (deterministic hashing embedder).
		for query, want := range map[string]string{
			"how long to bake bread dough with flour and yeast": urls[0],
			"which planets can I see through a telescope":       urls[1],
			"tacking a sailboat against the wind":               urls[2],
		} {
			code, res := carol.json(t, "GET", "/v1/search?mode=semantic&job_id="+jobID+"&q="+strings.ReplaceAll(query, " ", "+"), nil)
			if code != 200 || res["mode"] != "semantic" {
				t.Fatalf("semantic search %d %v", code, res)
			}
			hits := res["data"].([]any)
			if len(hits) != 3 || hits[0].(map[string]any)["url"] != want {
				t.Errorf("%q: first hit %v, want %s", query, hits, want)
			}
			if hits[0].(map[string]any)["match"] == nil {
				t.Errorf("%q: no match span", query)
			}
		}
		// P1-4: passages below the model's cut-off are left out. The fake model has none, so ask the store itself with
		// the stored vector of the first page: only that page is identical to it.
		var literal, owner string
		qv := &intelligence.QueryVector{}
		if err := e.pool.QueryRow(ctx, `SELECT c.embedding::text, c.embedding_model, c.embedding_version, c.owner
			FROM ai_chunks c JOIN extraction_sources s USING (source_id)
			WHERE c.job_id = $1 AND s.submitted_url = $2 ORDER BY c.char_start LIMIT 1`, jobID, urls[0]).
			Scan(&literal, &qv.Model, &qv.Version, &owner); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(literal), &qv.Vector); err != nil {
			t.Fatal(err)
		}
		for min, want := range map[float64]int{0: 3, 0.99: 1} {
			qv.MinScore = min
			hits, err := intelligence.NewPostgres(e.pool).NearestSources(ctx, owner, qv, intelligence.SemanticQuery{JobID: jobID, Limit: 10})
			if err != nil || len(hits) != want {
				t.Errorf("cut-off %v: %d hits (want %d) %v", min, len(hits), want, err)
			}
		}
		if _, res := dave.json(t, "GET", "/v1/search?mode=semantic&q=bake+bread", nil); len(res["data"].([]any)) != 0 {
			t.Errorf("dave sees carol's chunks: %v", res["data"])
		}
		var chunks int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM ai_chunks WHERE job_id = $1`, jobID).Scan(&chunks)
		if code, _ := carol.json(t, "DELETE", "/v1/extractions/"+jobID, nil); code != 202 || chunks < 3 {
			t.Fatalf("delete %d (chunks %d)", code, chunks)
		}
		deadline := time.Now().Add(30 * time.Second)
		for {
			_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM ai_chunks WHERE job_id = $1`, jobID).Scan(&chunks)
			if chunks == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("chunks not purged: %d", chunks)
			}
			time.Sleep(time.Second)
		}
		if _, res := carol.json(t, "GET", "/v1/search?mode=semantic&q=bake+bread", nil); len(res["data"].([]any)) != 0 {
			t.Errorf("deleted job still searchable: %v", res["data"])
		}
	})
}
