package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func check(t *testing.T, tool, exceptions, report string) (string, error) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "e.yaml")
	if err := os.WriteFile(f, []byte(exceptions), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := run(tool, f, strings.NewReader(report), &out, now)
	return out.String(), err
}

const (
	none = "vulnerabilities: []\n"

	goReport = `{"config":{}}
{"osv":{"id":"GO-1","aliases":["CVE-1"]}}
{"finding":{"osv":"GO-1","fixed_version":"v1.2.0","trace":[{"module":"m","version":"v1.0.0","function":"F"}]}}`
	pipReport = `{"dependencies":[{"name":"p","version":"1","vulns":[{"id":"PYSEC-1","aliases":["CVE-1"],"fix_versions":["2"]}]}]}`
	npmReport = `{"auditReportVersion":2,"vulnerabilities":{
"a":{"fixAvailable":true,"via":[{"title":"t","url":"https://github.com/advisories/GHSA-1","severity":"high"}]},
"b":{"fixAvailable":true,"via":["a"]}}}`
	sarif = `{"runs":[{"tool":{"driver":{},"extensions":[{"rules":[
{"id":"go/bad","properties":{"security-severity":"8.1"}},{"id":"go/minor","properties":{"security-severity":"4.0"}}]}]},
"results":[{"ruleId":"go/bad","message":{"text":"x"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"pkg/a.go"},"region":{"startLine":3}}}]},
{"ruleId":"go/minor","message":{"text":"y"}}]}]}`
)

func except(id, extra string) string {
	return "vulnerabilities:\n  - id: " + id + "\n    statement: not reachable\n    expired_at: 2027-01-10\n" + extra
}

func TestFindingsFailUnlessExcepted(t *testing.T) {
	for _, c := range []struct{ tool, report, exception string }{
		{"govulncheck", goReport, except("CVE-1", "")},
		{"pip-audit", pipReport, except("CVE-1", "")},
		{"npm", npmReport, except("GHSA-1", "")},
		{"codeql", sarif, except("go/bad", "    paths: [pkg/a.go]\n")},
	} {
		if out, err := check(t, c.tool, none, c.report); err == nil || !strings.Contains(err.Error(), "1 problem") {
			t.Errorf("%s without exception: err=%v\n%s", c.tool, err, out)
		}
		if out, err := check(t, c.tool, c.exception, c.report); err != nil || !strings.Contains(out, "excepted:") {
			t.Errorf("%s with exception: err=%v\n%s", c.tool, err, out)
		}
	}
	if _, err := check(t, "codeql", except("go/bad", "    paths: [pkg/b.go]\n"), sarif); err == nil {
		t.Error("a CodeQL exception covered another file")
	}
	if _, err := check(t, "codeql", except("go/bad", ""), sarif); err == nil {
		t.Error("a CodeQL exception without paths covered every file")
	}
}

func TestOnlyFixableAndReachableFindingsCount(t *testing.T) {
	for tool, report := range map[string]string{
		"govulncheck": `{"config":{}}{"finding":{"osv":"GO-1","trace":[{"module":"m","function":"F"}]}}{"finding":{"osv":"GO-2","fixed_version":"v2","trace":[{"module":"m"}]}}`,
		"pip-audit":   `{"dependencies":[{"name":"p","version":"1","vulns":[{"id":"X","fix_versions":[]}]}]}`,
		"npm": `{"auditReportVersion":2,"vulnerabilities":{"a":{"fixAvailable":false,"via":[{"url":"u/G","severity":"high"}]},
"b":{"fixAvailable":true,"via":[{"url":"u/H","severity":"moderate"}]}}}`,
	} {
		if out, err := check(t, tool, none, report); err != nil {
			t.Errorf("%s: %v\n%s", tool, err, out)
		}
	}
}

// A scanner that broke must not look like a clean scan.
func TestBrokenReportsFail(t *testing.T) {
	for _, tool := range []string{"govulncheck", "pip-audit", "npm", "codeql"} {
		for _, report := range []string{"", "{}", `{"error":{"code":"ENOAUDIT"}}`, "not json"} {
			if _, err := check(t, tool, none, report); err == nil {
				t.Errorf("%s accepted %q", tool, report)
			}
		}
	}
	if _, err := check(t, "pip-audit", none, `{"dependencies":[{"name":"p","skip_reason":"not found"}]}`); err == nil {
		t.Error("a skipped package passed")
	}
}

func TestExceptionRules(t *testing.T) {
	entry := func(statement, until string) string {
		return "vulnerabilities:\n  - id: X\n    statement: " + statement + "\n    expired_at: " + until + "\n"
	}
	for name, e := range map[string]string{
		"expired": entry("r", "2026-12-10"), "too far": entry("r", "2027-06-01"), "no date": entry("r", `""`),
		"no reason": entry(`""`, "2027-01-10"), "unknown field": none + "other: 1\n", "empty file": "",
	} {
		if _, err := check(t, "exceptions", e, ""); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := check(t, "exceptions", entry("r", "2027-01-10"), ""); err != nil {
		t.Error(err)
	}
}
