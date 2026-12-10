// Phase 11.3 end-to-end: W3C trace context crosses the asynchronous boundaries. A request
// with a traceparent produces Kafka messages (API → worker) and outcome events (worker →
// consumers) that carry the same trace ID, although no service exports spans here.
package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	"github.com/segmentio/kafka-go"
)

func phase113Subtests(t *testing.T, ctx context.Context, e *xenv) {
	fx := "http://" + fixHost
	t.Run("phase 11.3: trace context flows API → Kafka → worker → outcome events", func(t *testing.T) {
		s := e.login(t, "alice@example.com")
		traceID := fmt.Sprintf("%032x", time.Now().UnixNano())
		parent := "00-" + traceID + "-00f067aa0ba902b7-01"
		body, _ := json.Marshal(map[string]any{"urls": []string{fx + "/fixtures/article.html?trace=" + traceID[:8]},
			"refresh": true})
		req, _ := http.NewRequest("POST", e.api.URL+"/v1/extractions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("traceparent", parent)
		req.AddCookie(s.cookie)
		req.Header.Set(auth.CSRFHeader, s.csrf)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var job map[string]any
		_ = json.Unmarshal(raw, &job)
		if resp.StatusCode != 202 {
			t.Fatalf("submit %d %s", resp.StatusCode, raw)
		}
		done := s.waitTerminal(t, job["job_id"].(string))
		src := sourceOf(t, done)
		if src["status"] != "succeeded" {
			t.Fatalf("source %v", src)
		}
		sourceID := src["source_id"].(string)

		// The worker's outcome events for this source carry the request's trace ID.
		for _, topic := range []string{contract.TopicCompleted, contract.TopicProcessed} {
			found := ""
			deadline := time.Now().Add(30 * time.Second)
			for _, p := range []int{0, 1, 2, 3, 4, 5} {
				r := kafka.NewReader(kafka.ReaderConfig{Brokers: e.brokers, Topic: topic, Partition: p, MaxWait: 500 * time.Millisecond})
				_ = r.SetOffset(kafka.FirstOffset)
				for found == "" && time.Now().Before(deadline) {
					rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
					m, err := r.ReadMessage(rctx)
					cancel()
					if err != nil {
						break // partition exhausted (or absent)
					}
					if string(m.Key) != sourceID {
						continue
					}
					for _, h := range m.Headers {
						if h.Key == "traceparent" {
							found = string(h.Value)
						}
					}
					if found == "" {
						found = "missing"
					}
				}
				_ = r.Close()
				if found != "" {
					break
				}
			}
			if found == "" || found == "missing" || !strings.Contains(found, traceID) {
				t.Fatalf("%s for source %s: traceparent %q, want trace %s", topic, sourceID, found, traceID)
			}
		}
	})
}
