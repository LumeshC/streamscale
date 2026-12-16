package main

import (
	"testing"
	"time"
)

func TestDistPercentiles(t *testing.T) {
	var s []time.Duration
	for i := 100; i >= 1; i-- { // unsorted input
		s = append(s, time.Duration(i)*time.Millisecond)
	}
	d := dist(s)
	if d.N != 100 || d.P50 != 50 || d.P95 != 95 || d.P99 != 99 || d.Max != 100 {
		t.Fatalf("got %+v", d)
	}
	if got := dist(nil); got.N != 0 {
		t.Fatalf("empty: %+v", got)
	}
}

func TestRunUsersAreStableAndDistinct(t *testing.T) {
	a, b := runUsers("r1", 50), runUsers("r1", 50)
	seen := map[string]bool{}
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("not stable")
		}
		seen[a[i]] = true
	}
	if len(seen) != 50 {
		t.Fatalf("%d distinct users", len(seen))
	}
	if runUsers("r2", 1)[0] == a[0] {
		t.Fatal("runs share users")
	}
}
