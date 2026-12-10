package contract

import "testing"

func TestIsDocument(t *testing.T) {
	for u, want := range map[string]bool{
		"https://example.com/report.pdf":       true,
		"https://example.com/a/Report.PDF?v=2": true,
		"https://example.com/b.xlsx":           true,
		"https://example.com/scan.jpeg":        true,
		"https://example.com/":                 false,
		"https://example.com/page?file=a.pdf":  false,
		"https://example.com/feed.xml":         false,
		"https://example.pdf":                  false,
		"://bad":                               false,
	} {
		if got := IsDocument(u, Options{}); got != want {
			t.Errorf("%s: %v", u, got)
		}
	}
	if !IsDocument("https://example.com/", Options{OCR: true}) {
		t.Error("OCR sources are documents")
	}
}
