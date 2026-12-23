package config

import (
	"strings"
	"testing"
	"time"
)

func TestDefaults(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":8082" || c.RequestTimeout != 5*time.Second || c.MaxRange != 168*time.Hour ||
		c.DefaultRange != time.Hour || !c.RedisEnabled || c.DBMaxConns != 10 {
		t.Fatalf("%+v", c)
	}
}

func TestRejectsInvalid(t *testing.T) {
	t.Setenv("API_DEFAULT_RANGE_MINUTES", "100000")
	t.Setenv("API_MAX_RANGE_HOURS", "1")
	if _, err := Load(); err == nil {
		t.Fatal("default range larger than max must be rejected")
	}
}

func TestOverrides(t *testing.T) {
	t.Setenv("API_REQUEST_TIMEOUT_MS", "1500")
	t.Setenv("REDIS_ENABLED", "false")
	c, err := Load()
	if err != nil || c.RequestTimeout != 1500*time.Millisecond || c.RedisEnabled {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestConnectionLimits(t *testing.T) {
	for _, key := range []string{"API_DB_MAX_CONNS", "API_EXTRACTION_DB_MAX_CONNS"} {
		for value, ok := range map[string]bool{"": true, "1": true, " 20 ": true, "1000": true,
			"0": false, "-1": false, "1001": false, "4294967306": false, "ten": false} {
			t.Run(key+"="+value, func(t *testing.T) {
				t.Setenv(key, value)
				if _, err := Load(); (err == nil) != ok || (err != nil && !strings.Contains(err.Error(), key)) {
					t.Fatalf("accepted=%v, want %v: %v", err == nil, ok, err)
				}
			})
		}
	}
}

func TestRole(t *testing.T) {
	for role, want := range map[string][2]bool{"": {true, true}, "all": {true, true}, "serve": {true, false}, "background": {false, true}} {
		t.Run(role, func(t *testing.T) {
			if role != "" {
				t.Setenv("API_ROLE", role)
			}
			c, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if got := [2]bool{c.Serves(), c.RunsLoops()}; got != want {
				t.Fatalf("API_ROLE=%q: serves, loops = %v, want %v", role, got, want)
			}
		})
	}
	for _, bad := range []string{"Serve", "worker", " all"} {
		t.Setenv("API_ROLE", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "API_ROLE") {
			t.Fatalf("API_ROLE=%q accepted (err %v)", bad, err)
		}
	}
}

// P1-3: the demo analytics are for development only, so nothing but "true" switches them on.
func TestDemoAnalyticsAreOffByDefault(t *testing.T) {
	for v, want := range map[string]bool{"": false, "false": false, "1": false, "true": true} {
		t.Setenv("DEMO_ANALYTICS", v)
		c, err := Load()
		if err != nil || c.DemoAnalytics != want {
			t.Fatalf("%q: %v %v", v, c.DemoAnalytics, err)
		}
	}
}
