package migrations

import "testing"

func TestVersionOf(t *testing.T) {
	v, err := versionOf("0001_events.sql")
	if err != nil || v != 1 {
		t.Fatalf("v=%d err=%v", v, err)
	}
	v2, err := versionOf("0002_reliability.sql")
	if err != nil || v2 != 2 {
		t.Fatalf("v2=%d err=%v", v2, err)
	}
	v3, err := versionOf("0003_metrics_windows.sql")
	if err != nil || v3 != 3 {
		t.Fatalf("v3=%d err=%v", v3, err)
	}
	if _, err := versionOf("bad.sql"); err == nil {
		t.Fatal("expected error")
	}
}

func TestFileNamesSequential(t *testing.T) {
	names, err := fileNames()
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range names {
		v, err := versionOf(n)
		if err != nil {
			t.Fatal(err)
		}
		if v != i+1 {
			t.Fatalf("migration %s has version %d, want %d (gap or duplicate)", n, v, i+1)
		}
	}
	if len(names) < 5 {
		t.Fatalf("expected at least 5 migrations, got %d", len(names))
	}
}
