// Phase 15.3 end-to-end: the AI guide of a website report, made by the intelligence worker (fake provider).
package e2e_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func phase153Subtests(t *testing.T, ctx context.Context, e *xenv) {
	for _, u := range []string{"paul", "quinn"} {
		if _, err := e.auth.CreateUser(ctx, u+"@example.com", userPassword, "user"); err != nil {
			t.Fatal(err)
		}
	}
	e.runReports(3)
	defer e.runReports(0)
	var site, rep string
	// guided waits until a guide run has ended and returns it.
	guided := func(t *testing.T, s *session, rep, runID string) map[string]any {
		t.Helper()
		for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			_, g := s.json(t, "GET", "/v1/reports/"+rep+"/guide", nil)
			runs := []any{g["plan"], g["suggestions"]}
			if qs, ok := g["questions"].([]any); ok {
				runs = append(runs, qs...)
			}
			for _, r := range runs {
				if m, ok := r.(map[string]any); ok && m["run_id"] == runID && (m["status"] == "succeeded" || m["status"] == "failed") {
					return m
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("guide run %s did not end: %v", runID, g)
			}
		}
	}

	t.Run("phase 15.3: a plan names the report's findings, problems first, with StreamScale's repair steps", func(t *testing.T) {
		paul := e.login(t, "paul@example.com")
		site = paul.addSite(t, "https://faults.test/")
		if code, m := paul.json(t, "PATCH", "/v1/sites/"+site, map[string]any{"business": "two\nlines"}); code != 400 {
			t.Fatalf("a business line of two lines: %d %v", code, m)
		}
		if code, m := paul.json(t, "PATCH", "/v1/sites/"+site, map[string]any{"business": " bakery in Leeds "}); code != 200 || m["business"] != "bakery in Leeds" {
			t.Fatalf("business: %d %v", code, m)
		}
		rep = paul.startReport(t, site, 100)
		if code, m := paul.json(t, "POST", "/v1/reports/"+rep+"/guide", map[string]any{"kind": "plan"}); code != 409 || errCode(m) != "report_not_ended" {
			t.Errorf("plan of a running report: %d %v", code, m)
		}
		paul.waitReport(t, rep, 2*time.Minute)
		_, g := paul.json(t, "GET", "/v1/reports/"+rep+"/guide", nil)
		if g["plan"] != nil || g["suggestions"] != nil || len(g["questions"].([]any)) != 0 || g["questions_left_today"] != 3.0 {
			t.Fatalf("guide before asking: %v", g)
		}
		code, run := paul.json(t, "POST", "/v1/reports/"+rep+"/guide", map[string]any{"kind": "plan"})
		if code != http.StatusAccepted || run["status"] != "queued" || run["business"] != "bakery in Leeds" {
			t.Fatalf("ask for a plan: %d %v", code, run)
		}
		done := guided(t, paul, rep, run["run_id"].(string))
		if done["status"] != "succeeded" || done["model"] != "heuristic-v1" || done["stale"] != false {
			t.Fatalf("plan: %v", done)
		}
		found := map[string]bool{}
		_, sum := paul.json(t, "GET", "/v1/reports/"+rep, nil)
		for _, c := range sum["summary"].(map[string]any)["checks"].([]any) {
			found[c.(map[string]any)["check"].(string)] = true
		}
		out := done["output"].(map[string]any)
		steps := out["steps"].([]any)
		if len(steps) == 0 || len(steps) > 5 || out["business"] != true {
			t.Fatalf("plan output: %v", out)
		}
		seenOther := false
		for _, v := range steps {
			s := v.(map[string]any)
			if !found[s["check"].(string)] || s["how"] == "" || s["why"] == "" || s["count"].(float64) < 1 {
				t.Errorf("step %v", s)
			}
			if s["severity"] != "problem" {
				seenOther = true
			} else if seenOther {
				t.Errorf("a problem after a warning: %v", steps)
			}
		}
		if steps[0].(map[string]any)["severity"] != "problem" {
			t.Errorf("first step: %v", steps[0])
		}
		// The same plan again: no second run.
		if code, again := paul.json(t, "POST", "/v1/reports/"+rep+"/guide", map[string]any{"kind": "plan"}); code != 200 || again["run_id"] != run["run_id"] {
			t.Errorf("asking again: %d %v", code, again)
		}
		// A new business line makes the plan stale; asking again makes a new one.
		paul.json(t, "PATCH", "/v1/sites/"+site, map[string]any{"business": "cake shop"})
		_, g = paul.json(t, "GET", "/v1/reports/"+rep+"/guide", nil)
		if g["plan"].(map[string]any)["stale"] != true {
			t.Errorf("plan after the business changed: %v", g["plan"])
		}
		if code, again := paul.json(t, "POST", "/v1/reports/"+rep+"/guide", map[string]any{"kind": "plan"}); code != 202 || again["run_id"] == run["run_id"] {
			t.Errorf("asking after the business changed: %d %v", code, again)
		} else if p := guided(t, paul, rep, again["run_id"].(string)); p["stale"] != false || p["business"] != "cake shop" {
			t.Errorf("new plan: %v", p)
		}
	})

	t.Run("phase 15.3: suggested titles and descriptions keep their lengths", func(t *testing.T) {
		paul := e.login(t, "paul@example.com")
		code, run := paul.json(t, "POST", "/v1/reports/"+rep+"/guide", map[string]any{"kind": "suggestions"})
		if code != 202 {
			t.Fatalf("ask for suggestions: %d %v", code, run)
		}
		done := guided(t, paul, rep, run["run_id"].(string))
		if done["status"] != "succeeded" {
			t.Fatalf("suggestions: %v", done)
		}
		pages := map[string]map[string]any{}
		for _, v := range done["output"].(map[string]any)["pages"].([]any) {
			p := v.(map[string]any)
			pages[p["page"].(string)] = p
			title, desc := utf8.RuneCountInString(p["title"].(string)), utf8.RuneCountInString(p["description"].(string))
			if title < 10 || title > 60 || desc < 70 || desc > 160 || p["check_words"] == nil {
				t.Errorf("suggestion %v", p)
			}
		}
		if len(pages) == 0 || len(pages) > 5 || pages["/"] == nil || !slices.Contains(pages["/"]["problems"].([]any), any("title_missing")) {
			t.Errorf("pages: %v", pages)
		}
		// Three were made today (two plans, these suggestions); a fourth is refused, one already made is still returned.
		paul.json(t, "PATCH", "/v1/sites/"+site, map[string]any{"business": "bakery and cafe"})
		if code, m := paul.json(t, "POST", "/v1/reports/"+rep+"/guide", map[string]any{"kind": "plan"}); code != 429 || errCode(m) != "guide_limit" {
			t.Errorf("a fourth plan today: %d %v", code, m)
		}
		paul.json(t, "PATCH", "/v1/sites/"+site, map[string]any{"business": "cake shop"})
		if code, m := paul.json(t, "POST", "/v1/reports/"+rep+"/guide", map[string]any{"kind": "plan"}); code != 200 {
			t.Errorf("the plan already made: %d %v", code, m)
		}
	})

	t.Run("phase 15.3: questions are answered from the report, or not at all", func(t *testing.T) {
		paul := e.login(t, "paul@example.com")
		if code, m := paul.json(t, "POST", "/v1/reports/"+rep+"/questions", map[string]any{"question": strings.Repeat("why ", 80)}); code != 400 {
			t.Errorf("a long question: %d %v", code, m)
		}
		code, run := paul.json(t, "POST", "/v1/reports/"+rep+"/questions", map[string]any{"question": "Which pages answer with an error?"})
		if code != 202 || run["question"] != "Which pages answer with an error?" {
			t.Fatalf("ask: %d %v", code, run)
		}
		a := guided(t, paul, rep, run["run_id"].(string))["output"].(map[string]any)
		if a["answerable"] != true || a["based_on"].([]any)[0].(map[string]any)["id"] != "broken_page" {
			t.Errorf("answer: %v", a)
		}
		code, run = paul.json(t, "POST", "/v1/reports/"+rep+"/questions", map[string]any{"question": "What colour is my logo?"})
		if code != 202 {
			t.Fatalf("ask: %d %v", code, run)
		}
		if a := guided(t, paul, rep, run["run_id"].(string))["output"].(map[string]any); a["answerable"] != false || a["answer"] != "The report does not say." {
			t.Errorf("answer: %v", a)
		}
		code, run = paul.json(t, "POST", "/v1/reports/"+rep+"/questions", map[string]any{"question": "Is my page slow?"})
		if code != 202 {
			t.Fatalf("third question: %d %v", code, run)
		}
		guided(t, paul, rep, run["run_id"].(string))
		if code, m := paul.json(t, "POST", "/v1/reports/"+rep+"/questions", map[string]any{"question": "One more?"}); code != 429 || errCode(m) != "question_limit" {
			t.Errorf("a fourth question today: %d %v", code, m)
		}
		_, g := paul.json(t, "GET", "/v1/reports/"+rep+"/guide", nil)
		if g["questions_left_today"] != 0.0 || len(g["questions"].([]any)) != 3 {
			t.Errorf("guide: %v", g)
		}
	})

	t.Run("phase 15.3: nobody sees or asks about another user's report", func(t *testing.T) {
		quinn := e.login(t, "quinn@example.com")
		for _, c := range []struct {
			method, path string
			body         any
		}{
			{"GET", "/v1/reports/" + rep + "/guide", nil},
			{"POST", "/v1/reports/" + rep + "/guide", map[string]any{"kind": "plan"}},
			{"POST", "/v1/reports/" + rep + "/questions", map[string]any{"question": "Who owns this?"}},
		} {
			if code, m := quinn.json(t, c.method, c.path, c.body); code != 404 {
				t.Errorf("%s %s: %d %v", c.method, c.path, code, m)
			}
		}
	})

	t.Run("phase 15.3: a run whose worker stopped is made again; deleting the website deletes its guidance", func(t *testing.T) {
		paul := e.login(t, "paul@example.com")
		var id string
		if err := e.pool.QueryRow(ctx, `UPDATE site_guide_runs SET status = 'running', lease_owner = 'gone', attempts = 1,
				lease_expires_at = now() - interval '1 minute', output = NULL, completed_at = NULL
			WHERE report_id = $1 AND kind = 'suggestions' RETURNING run_id::text`, rep).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if done := guided(t, paul, rep, id); done["status"] != "succeeded" || done["attempts"] != 2.0 {
			t.Errorf("after the worker was lost: %v", done)
		}
		if code, _ := paul.json(t, "DELETE", "/v1/sites/"+site, nil); code != 204 {
			t.Fatalf("delete website: %d", code)
		}
		var left int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM site_guide_runs WHERE report_id = $1`, rep).Scan(&left); err != nil || left != 0 {
			t.Errorf("%d guide runs left (%v)", left, err)
		}
	})
}

// errCode is the code of an API error answer.
func errCode(m map[string]any) any {
	if e, ok := m["error"].(map[string]any); ok {
		return e["code"]
	}
	return nil
}
