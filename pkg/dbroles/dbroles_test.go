package dbroles

import (
	"regexp"
	"strings"
	"testing"
)

func TestFromURL(t *testing.T) {
	ro, err := FromURL(API, "postgres://ss_api:0123456789abcdef0123@db:5432/streamscale?sslmode=disable")
	if err != nil || ro.User != "ss_api" || ro.Password != "0123456789abcdef0123" || ro.Purpose != API {
		t.Fatalf("%+v %v", ro, err)
	}
	for name, u := range map[string]string{
		"no user":         "postgres://db:5432/streamscale",
		"short password":  "postgres://ss_api:short@db/streamscale",
		"upper case user": "postgres://SS_API:0123456789abcdef0123@db/streamscale",
		"reserved user":   "postgres://pg_api:0123456789abcdef0123@db/streamscale",
		"quote in user":   "postgres://ss%27api:0123456789abcdef0123@db/streamscale",
		"space in pass":   "postgres://ss_api:0123456789%20abcdef0123@db/streamscale",
		"not a url":       "::",
	} {
		if _, err := FromURL(API, u); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := FromURL("admin", "postgres://ss_admin:0123456789abcdef0123@db/streamscale"); err == nil {
		t.Error("unknown purpose accepted")
	}
}

func TestScramVerifier(t *testing.T) {
	re := regexp.MustCompile(`^SCRAM-SHA-256\$4096:[A-Za-z0-9+/=]{24}\$[A-Za-z0-9+/=]{44}:[A-Za-z0-9+/=]{44}$`)
	a, err := scramVerifier("0123456789abcdef0123")
	if err != nil || !re.MatchString(a) {
		t.Fatalf("%q %v", a, err)
	}
	b, _ := scramVerifier("0123456789abcdef0123")
	if a == b {
		t.Error("the same salt twice")
	}
	if strings.Contains(a, "0123456789abcdef") {
		t.Error("the password is in the verifier")
	}
}

func TestGrantsAreWellFormed(t *testing.T) {
	known := map[string]bool{}
	for _, p := range Purposes {
		known[p] = true
	}
	for table, by := range Grants {
		for p, priv := range by {
			if !known[p] {
				t.Errorf("%s: unknown purpose %q", table, p)
			}
			if priv != r && priv != ru && priv != rw {
				t.Errorf("%s/%s: %q", table, p, priv)
			}
		}
		if _, ok := by[Backup]; ok {
			t.Errorf("%s: the backup role reads everything through pg_read_all_data", table)
		}
	}
	for table := range ColumnGrants {
		if _, ok := Grants[table]; !ok {
			t.Errorf("column grants on %s, which has no line in Grants", table)
		}
	}
}
