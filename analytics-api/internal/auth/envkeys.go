package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

var keyIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type envKey struct {
	id   string
	hash [32]byte
}

// EnvKeys are the Phase 7 service keys from EXTRACTION_API_KEYS
// ("key_id:sha256hex,..."). Only hashes are held. They authenticate as the
// principal "key:<id>" (no user account).
type EnvKeys struct{ keys []envKey }

// ParseEnvKeys parses "key_id:sha256hex,key_id2:sha256hex". Errors are logged, so they name an
// entry by its position only: with id and key mixed up, the id would be the secret.
func ParseEnvKeys(spec string) (*EnvKeys, error) {
	k := &EnvKeys{}
	seen := map[string]bool{}
	entry := 0
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		entry++
		id, hexHash, ok := strings.Cut(part, ":")
		if !ok || !keyIDPattern.MatchString(id) {
			return nil, fmt.Errorf("EXTRACTION_API_KEYS: entry %d: want key_id:sha256hex", entry)
		}
		b, err := hex.DecodeString(strings.ToLower(hexHash))
		if err != nil || len(b) != 32 {
			return nil, fmt.Errorf("EXTRACTION_API_KEYS: entry %d: hash must be 64 hex chars (sha256 of the key)", entry)
		}
		if seen[id] {
			return nil, fmt.Errorf("EXTRACTION_API_KEYS: entry %d: key id used before", entry)
		}
		seen[id] = true
		var h [32]byte
		copy(h[:], b)
		k.keys = append(k.keys, envKey{id: id, hash: h})
	}
	return k, nil
}

// Configured reports whether any env key exists.
func (k *EnvKeys) Configured() bool { return k != nil && len(k.keys) > 0 }

// Match returns the key ID for a token. Every key is compared in constant
// time so timing does not reveal which keys exist.
func (k *EnvKeys) Match(token string) (string, bool) {
	if k == nil || token == "" || len(token) > 256 {
		return "", false
	}
	sum := sha256.Sum256([]byte(token))
	match := ""
	for _, key := range k.keys {
		if subtle.ConstantTimeCompare(sum[:], key.hash[:]) == 1 {
			match = key.id
		}
	}
	return match, match != ""
}
