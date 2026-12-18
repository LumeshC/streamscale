package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Argon2id parameters (OWASP Password Storage Cheat Sheet minimum: m=19 MiB, t=2, p=1).
const (
	argonMemoryKiB = 19 * 1024
	argonTime      = 2
	argonThreads   = 1
	argonKeyLen    = 32
	saltLen        = 16

	MinPasswordLen = 12
	MaxPasswordLen = 256
)

// ErrWeakPassword is returned for passwords outside the length policy.
var ErrWeakPassword = fmt.Errorf("password must be %d-%d characters", MinPasswordLen, MaxPasswordLen)

// passwordOK checks the length policy (also used to answer forms before any hashing).
func passwordOK(password string) (int, error) {
	n := utf8.RuneCountInString(password)
	if n < MinPasswordLen || len(password) > MaxPasswordLen || !utf8.ValidString(password) {
		return n, ErrWeakPassword
	}
	return n, nil
}

// HashPassword returns a PHC-format Argon2id hash.
func HashPassword(password string) (string, error) {
	if _, err := passwordOK(password); err != nil {
		return "", err
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemoryKiB, argonTime,
		argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

var errBadHash = errors.New("unsupported password hash")

// VerifyPassword checks password against a PHC Argon2id hash in constant time.
// Parameters are read from the hash, so stronger future settings stay verifiable.
func VerifyPassword(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errBadHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errBadHash
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || m == 0 || t == 0 || p == 0 ||
		m > 1<<20 || t > 16 {
		return false, errBadHash
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return false, errBadHash
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) == 0 || len(want) > 64 {
		return false, errBadHash
	}
	if len(password) > MaxPasswordLen {
		return false, nil
	}
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// Each check needs argonMemoryKiB, so unlimited parallel sign-ins exhaust the process: 100 at
// once killed the API at its 512 MB limit (2026-12-15 review). The limit is per process, as
// memory is; a check waits at most verifyWait for its turn.
const maxParallelVerify = 4

var (
	verifySlots = make(chan struct{}, maxParallelVerify)
	verifyWait  = 2 * time.Second
)

// verifyLimited is VerifyPassword with the limit; ErrBusy when no turn came in time.
func verifyLimited(ctx context.Context, password, encoded string) (bool, error) {
	t := time.NewTimer(verifyWait)
	defer t.Stop()
	select {
	case verifySlots <- struct{}{}:
	case <-t.C:
		return false, ErrBusy
	case <-ctx.Done():
		return false, ErrBusy
	}
	defer func() { <-verifySlots }()
	return VerifyPassword(password, encoded)
}

// dummyHash is verified when the email is unknown, so a login for a missing
// user costs the same time as one for an existing user (no enumeration).
var dummyHash = func() string {
	h, err := HashPassword("dummy-password-for-timing-equalization")
	if err != nil {
		panic(err)
	}
	return h
}()
