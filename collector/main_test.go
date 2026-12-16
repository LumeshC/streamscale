package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestCloseWhen(t *testing.T) {
	var draining atomic.Bool
	srv := httptest.NewServer(closeWhen(&draining, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	defer srv.Close()
	for _, want := range []bool{false, true} {
		draining.Store(want)
		resp, err := srv.Client().Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent || resp.Close != want {
			t.Errorf("draining %v: HTTP %d, closes %v", want, resp.StatusCode, resp.Close)
		}
	}
}
