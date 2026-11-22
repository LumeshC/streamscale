package config

import "testing"

func TestDefaultsAndValidation(t *testing.T) {
	t.Setenv("EGRESS_ALLOW_CIDRS", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != ":3128" || !c.AllowedPorts[443] || c.AllowedPorts[22] || len(c.AllowPrefixes) != 0 ||
		c.MaxBytes != 52428800 || c.DomainRPS != 5 || c.DomainBurst != 20 {
		t.Fatalf("defaults: %+v", c)
	}

	t.Setenv("EGRESS_ALLOW_CIDRS", "172.30.0.5")
	c, err = Load()
	if err != nil || len(c.AllowPrefixes) != 1 || c.AllowPrefixes[0].Bits() != 32 {
		t.Fatalf("allowlist: %+v %v", c.AllowPrefixes, err)
	}

	for k, v := range map[string]string{"EXTRACTION_ALLOWED_PORTS": "80,abc", "EGRESS_ALLOW_CIDRS": "nope", "EGRESS_MAX_BYTES": "0"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%s accepted", k, v)
			}
		})
	}
}
