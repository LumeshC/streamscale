// Phase 13.2 end-to-end: the checks of a website report. One fixture website has every fault at
// least once, another has none; both are read over real https.
package e2e_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/csv"
	"encoding/json"
	"encoding/pem"
	"maps"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
)

// siteCertificates makes a throwaway authority and certificates for the https websites: the one of
// faults.test ends in 10 days. ca replaces the worker's list of trusted authorities.
func siteCertificates(t *testing.T) (ca testcontainers.ContainerFile, certs []testcontainers.ContainerFile) {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	pemOf := func(kind string, der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}) }
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "e2e"}, NotBefore: now.Add(-time.Hour),
		NotAfter: now.AddDate(1, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, &caKey.PublicKey, caKey)
	must(err)
	file := func(path string, b []byte) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{Reader: bytes.NewReader(b), ContainerFilePath: path, FileMode: 0o644}
	}
	hosts := map[string]int{"faults.test": 10, "good.test": 365, "expired.test": -2}
	maps.Copy(hosts, guideCertificates)
	for host, days := range hosts {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		must(err)
		leaf := &x509.Certificate{SerialNumber: big.NewInt(int64(days + 10)), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
			NotBefore: now.AddDate(0, 0, -30), NotAfter: now.AddDate(0, 0, days), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, root, &key.PublicKey, caKey)
		must(err)
		keyDER, err := x509.MarshalECPrivateKey(key)
		must(err)
		certs = append(certs, file("/tls/"+host+".crt", pemOf("CERTIFICATE", der)), file("/tls/"+host+".key", pemOf("EC PRIVATE KEY", keyDER)))
	}
	// A path, not a reader: every worker the tests start needs the file again.
	path := t.TempDir() + "/ca.pem"
	must(os.WriteFile(path, pemOf("CERTIFICATE", rootDER), 0o600))
	return testcontainers.ContainerFile{HostFilePath: path, FileMode: 0o644,
		ContainerFilePath: "/usr/local/lib/python3.12/site-packages/certifi/cacert.pem"}, certs
}

func phase132Subtests(t *testing.T, ctx context.Context, e *xenv) {
	if _, err := e.auth.CreateUser(ctx, "kate@example.com", userPassword, "user"); err != nil {
		t.Fatal(err)
	}
	findings := func(t *testing.T, s *session, rep string) map[string]map[string]map[string]any {
		t.Helper()
		out := map[string]map[string]map[string]any{} // check -> path ("" = website) -> details
		cursor := ""
		for {
			code, m := s.json(t, "GET", "/v1/reports/"+rep+"/findings?limit=20"+cursor, nil)
			if code != 200 {
				t.Fatalf("findings: %d %v", code, m)
			}
			for _, v := range m["data"].([]any) {
				f := v.(map[string]any)
				u, _ := f["url"].(string)
				u = strings.TrimPrefix(u, "https://faults.test")
				c := f["check"].(string)
				if out[c] == nil {
					out[c] = map[string]map[string]any{}
				}
				out[c][u] = f["details"].(map[string]any)
			}
			next, _ := m["page"].(map[string]any)["next_cursor"].(string)
			if next == "" {
				return out
			}
			cursor = "&cursor=" + next
		}
	}

	t.Run("phase 13.2: every fault is found, where it is", func(t *testing.T) {
		kate := e.login(t, "kate@example.com")
		rep := kate.startReport(t, kate.addSite(t, "https://faults.test/"), 100)
		if code, _ := kate.json(t, "GET", "/v1/reports/"+rep+"/download", nil); code != 409 {
			t.Errorf("download of a running report: %d", code)
		}
		done := kate.waitReport(t, rep, 2*time.Minute)
		if done["end_reason"] != "all_pages_read" {
			t.Fatalf("report %v", done)
		}
		got := findings(t, kate, rep)
		read := []string{"", "/chain3", "/dup1", "/dup2", "/long", "/noindex", "/header-noindex", "/canonical", "/two-headings", "http://faults.test/plain"}
		read[0] = "/"
		want := map[string][]string{
			"broken_page": {"/gone", "/fail"}, "redirect_loop": {"/loop"}, "redirect_chain": {"/chain1"}, "not_checked": {"/forbidden"},
			"title_missing": {"/"}, "title_duplicate": {"/dup1", "/dup2"}, "title_long": {"/long"},
			"description_missing": {"/"}, "description_duplicate": {"/dup1", "/dup2"}, "heading_missing": {"/"},
			"heading_multiple": {"/two-headings"}, "noindex": {"/noindex", "/header-noindex"}, "canonical_elsewhere": {"/canonical"},
			"robots_blocked": {"/blocked"}, "sitemap_missing": {""}, "image_alt_missing": {"/"}, "language_missing": {"/"},
			"viewport_missing": {"/"}, "no_https": {"http://faults.test/plain"}, "http_not_redirected": {""}, "insecure_content": {"/"},
			"certificate_expiring": {""}, "hsts_missing": read[:len(read)-1], "csp_missing": read, "nosniff_missing": read,
			"referrer_policy_missing": read, "contact_missing": {""}, "privacy_missing": {""},
			"text_thin":           {"/", "/chain3", "/dup1", "/dup2", "/long", "/two-headings", "http://faults.test/plain"},
			"share_image_missing": {"/", "/chain3", "/dup1", "/dup2", "/long", "/canonical", "/two-headings", "http://faults.test/plain"},
		}
		for check, urls := range want {
			if len(got[check]) != len(urls) {
				t.Errorf("%s: %v, want %v", check, got[check], urls)
				continue
			}
			for _, u := range urls {
				if _, ok := got[check][u]; !ok {
					t.Errorf("%s: %v, want %v", check, got[check], urls)
				}
			}
		}
		for check := range got {
			if want[check] == nil {
				t.Errorf("unexpected %s: %v", check, got[check])
			}
		}
		if t.Failed() {
			t.FailNow()
		}
		// The broken page is linked from the start page and from the page behind the redirects.
		if d := got["broken_page"]["/gone"]; d["http_status"] != 404.0 || d["links_in"] != 2.0 || len(d["linked_from"].([]any)) != 2 {
			t.Errorf("linked from: %v", d)
		}
		if d := got["insecure_content"]["/"]; d["examples"].([]any)[0] != "http://cdn.other.test/a.png" {
			t.Errorf("insecure content: %v (parameters must not be stored)", d)
		}
		if d := got["image_alt_missing"]["/"]; d["without_alt"] != 1.0 || d["images"] != 2.0 {
			t.Errorf("images: %v", d)
		}
		sum := done["summary"].(map[string]any)
		ms := sum["response_ms"].(map[string]any)
		if sum["checked_pages"] != float64(len(read)) || len(sum["checks"].([]any)) != len(want) || sum["external_links"] != 1.0 ||
			ms["max"].(float64) < ms["median"].(float64) || sum["page_bytes"].(map[string]any)["median"].(float64) < 100 {
			t.Errorf("summary: %v", sum)
		}

		// Filters and exports.
		if _, m := kate.json(t, "GET", "/v1/reports/"+rep+"/findings?check=broken_page", nil); len(m["data"].([]any)) != 2 {
			t.Errorf("one check: %v", m)
		}
		if code, _ := kate.json(t, "GET", "/v1/reports/"+rep+"/findings?check=nonsense", nil); code != 400 {
			t.Errorf("unknown check: %d", code)
		}
		code, b := kate.do(t, "GET", "/v1/reports/"+rep+"/download", nil, false)
		var export struct {
			Report          map[string]any
			Findings, Pages []map[string]any
		}
		if err := json.Unmarshal(b, &export); err != nil || code != 200 || len(export.Findings) < 40 || export.Report["report_id"] != rep {
			t.Errorf("JSON export: %d %v %d findings", code, err, len(export.Findings))
		}
		for _, p := range export.Pages {
			if p["kind"] == "probe" {
				t.Errorf("internal row exported: %v", p)
			}
		}
		for table, rows := range map[string]int{"": len(export.Findings), "&table=pages": len(export.Pages)} {
			code, b = kate.do(t, "GET", "/v1/reports/"+rep+"/download?format=csv"+table, nil, false)
			recs, err := csv.NewReader(bytes.NewReader(b)).ReadAll()
			if code != 200 || err != nil || len(recs) != rows+1 {
				t.Errorf("CSV export%s: %d %v %d rows, want %d", table, code, err, len(recs), rows+1)
			}
		}
		alice := e.login(t, "alice@example.com")
		for _, p := range []string{"/findings", "/download"} {
			if code, _ := alice.json(t, "GET", "/v1/reports/"+rep+p, nil); code != 404 {
				t.Errorf("%s as another user: %d", p, code)
			}
		}
	})

	t.Run("phase 13.2: a faultless website has no findings", func(t *testing.T) {
		kate := e.login(t, "kate@example.com")
		rep := kate.startReport(t, kate.addSite(t, "https://good.test"), 100)
		done := kate.waitReport(t, rep, 2*time.Minute)
		if got := findings(t, kate, rep); len(got) != 0 {
			t.Errorf("findings: %v", got)
		}
		if s := done["summary"].(map[string]any); done["end_reason"] != "all_pages_read" || s["checked_pages"] != 2.0 {
			t.Errorf("report %v", done)
		}
	})
}
