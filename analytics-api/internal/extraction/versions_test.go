package extraction

import (
	"strings"
	"testing"
)

func TestCanonicalURL(t *testing.T) {
	cases := map[string]string{
		"https://e.example/p?utm_source=x&b=2&a=1#frag":      "https://e.example/p?a=1&b=2",
		"https://e.example/p?fbclid=1&gclid=2&q=s":           "https://e.example/p?q=s",
		"https://e.example":                                  "https://e.example/",
		"https://e.example/p?b=2&b=1&flag":                   "https://e.example/p?b=1&b=2&flag",
		"https://e.example/p?UTM_Campaign=x":                 "https://e.example/p",
		"https://e.example/p?q=caf%C3%A9&utm_medium=email":   "https://e.example/p?q=caf%C3%A9",
		"https://e.example/p?mc_cid=1&mc_eid=2&_hsenc=3&x=1": "https://e.example/p?x=1",
	}
	for in, want := range cases {
		if got := CanonicalURL(in); got != want {
			t.Errorf("CanonicalURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDocumentKey(t *testing.T) {
	a := DocumentKey("user:a", "https://e.example/", "auto", "auto", false, "extraction-config/1")
	if len(a) != 64 || a != DocumentKey("user:a", "https://e.example/", "auto", "auto", false, "extraction-config/1") {
		t.Fatalf("key not stable: %s", a)
	}
	for _, other := range []string{
		DocumentKey("user:b", "https://e.example/", "auto", "auto", false, "extraction-config/1"),
		DocumentKey("user:a", "https://e.example/x", "auto", "auto", false, "extraction-config/1"),
		DocumentKey("user:a", "https://e.example/", "news", "auto", false, "extraction-config/1"),
		DocumentKey("user:a", "https://e.example/", "auto", "always", false, "extraction-config/1"),
		DocumentKey("user:a", "https://e.example/", "auto", "auto", true, "extraction-config/1"),
		DocumentKey("user:a", "https://e.example/", "auto", "auto", false, "extraction-config/2"),
	} {
		if other == a {
			t.Error("identity field ignored")
		}
	}
}

func TestDiffSnapshots(t *testing.T) {
	title1, title2 := "Birds", "Coastal birds"
	a := &Snapshot{Title: &title1,
		Paragraphs: []string{"Updated ⟨time⟩ UTC", "Count covered 12 km.", "Terns arrived in April.", "Gulls stayed."},
		Metadata:   map[string]any{"description": "d", "language": "en"},
		Structured: map[string]any{"offers": []any{map[string]any{"price": "1"}}},
		Links:      []string{"https://e.example/a"}}
	b := &Snapshot{Title: &title2,
		Paragraphs: []string{"Updated ⟨time⟩ UTC", "Count covered 12 km.", "Terns arrived in May.", "Ospreys seen.", "Gulls stayed."},
		Metadata:   map[string]any{"description": "e", "language": "en"},
		Structured: map[string]any{"offers": []any{map[string]any{"price": "2"}}, "sku": "x"},
		Links:      []string{"https://e.example/a", "https://e.example/b"}}
	d := DiffSnapshots(a, b)
	if d.Unchanged || d.Title == nil || *d.Title[1] != "Coastal birds" {
		t.Fatalf("title %+v", d.Title)
	}
	if d.Text.Added != 2 || d.Text.Removed != 1 {
		t.Errorf("text +%d -%d", d.Text.Added, d.Text.Removed)
	}
	ops := ""
	for _, h := range d.Text.Hunks {
		ops += h.Op[:1]
	}
	if ops != "edie" {
		t.Errorf("hunk ops %q", ops)
	}
	if d.Metadata.Changed != 1 || d.Structured.Changed != 1 || d.Structured.Added != 1 {
		t.Errorf("keyed %+v %+v", d.Metadata, d.Structured)
	}
	if len(d.Links.Added) != 1 || len(d.Links.Removed) != 0 {
		t.Errorf("links %+v", d.Links)
	}
	if same := DiffSnapshots(a, a); !same.Unchanged {
		t.Error("identical snapshots must be unchanged")
	}

	// Long equal runs are collapsed; context around changes is kept.
	long := make([]string, 50)
	for i := range long {
		long[i] = "p" + strings.Repeat("x", i)
	}
	changed := append(append([]string{}, long...), "new")
	dl := DiffSnapshots(&Snapshot{Paragraphs: long}, &Snapshot{Paragraphs: changed})
	if len(dl.Text.Hunks) != 2 || dl.Text.Hunks[0].Paragraphs != nil || dl.Text.Hunks[0].Count != 50 {
		t.Errorf("collapse %+v", dl.Text.Hunks)
	}
}
