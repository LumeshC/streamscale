// Package visit is the contract between the visit collector and the stream processor (Phase 14).
package visit

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

const (
	Topic         = "site.events"
	DLQTopic      = "site.events.dlq"
	Partitions    = 3
	SchemaVersion = 1
)

// What happened on the website.
const (
	PageView = "pageview"
	Action   = "action"
	Consent  = "consent" // the visitor agreed to the cookie; not a page view of its own
)

// Event is one message of the topic, with the site key as message key. It holds nothing that names
// a person: no IP address, no full browser string, no cookie value, no page parameters except utm_*.
type Event struct {
	Version  int       `json:"v"`
	ID       string    `json:"id"`  // UUID; a repeated delivery has the same one
	Key      string    `json:"key"` // the website's public tracking key; may be unknown
	Time     time.Time `json:"time"`
	Type     string    `json:"type"`
	Host     string    `json:"host"` // of the visited page, without "www."
	Path     string    `json:"path"`
	Referrer string    `json:"referrer,omitempty"` // host only; empty: none or the website itself
	Source   string    `json:"utm_source,omitempty"`
	Medium   string    `json:"utm_medium,omitempty"`
	Campaign string    `json:"utm_campaign,omitempty"`
	Device   string    `json:"device"`
	Browser  string    `json:"browser"`
	Country  string    `json:"country,omitempty"` // ISO 3166-1 alpha-2; empty: unknown
	Action   string    `json:"action,omitempty"`
	Visitor  string    `json:"visitor,omitempty"` // VisitorHash; empty: no consent
	New      bool      `json:"new,omitempty"`     // the cookie was set just before: the visitor's first day
	// Entry: the visitor came from outside the website (or the browser does not say from where). A
	// Consent repeats Entry, Referrer and the utm values of the page view it was given on.
	Entry bool `json:"entry,omitempty"`
	// Spike: one network has sent the website most of its visits within the hour, and many. Which one is not said.
	Spike bool `json:"spike,omitempty"`
}

// ValidKey reports whether s has the form of a tracking key or a cookie value: 32 lower-case
// hexadecimal digits.
func ValidKey(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// VisitorHash replaces the cookie value. The site key is part of it, so a person has a different
// hash on every website. After a new key all visitors count as new.
func VisitorHash(key, cookie string) string {
	sum := sha256.Sum256([]byte(key + ":" + cookie))
	return hex.EncodeToString(sum[:16])
}
