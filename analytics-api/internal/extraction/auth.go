package extraction

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/redis/go-redis/v9"
)

var keyIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type apiKey struct {
	id   string
	hash [32]byte
}

// Keys holds API key hashes. Plaintext keys are never stored.
type Keys struct{ keys []apiKey }

// ParseKeys parses "key_id:sha256hex,key_id2:sha256hex".
func ParseKeys(spec string) (*Keys, error) {
	k := &Keys{}
	seen := map[string]bool{}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, hexHash, ok := strings.Cut(part, ":")
		if !ok || !keyIDPattern.MatchString(id) {
			return nil, fmt.Errorf("EXTRACTION_API_KEYS: entry %d: want key_id:sha256hex", len(k.keys)+1)
		}
		b, err := hex.DecodeString(strings.ToLower(hexHash))
		if err != nil || len(b) != 32 {
			return nil, fmt.Errorf("EXTRACTION_API_KEYS: key %q: hash must be 64 hex chars (sha256 of the key)", id)
		}
		if seen[id] {
			return nil, fmt.Errorf("EXTRACTION_API_KEYS: duplicate key id %q", id)
		}
		seen[id] = true
		var h [32]byte
		copy(h[:], b)
		k.keys = append(k.keys, apiKey{id: id, hash: h})
	}
	return k, nil
}

// Configured reports whether any key exists.
func (k *Keys) Configured() bool { return k != nil && len(k.keys) > 0 }

// Authenticate returns the key ID for a bearer token. It compares against
// every key in constant time so timing does not reveal which keys exist.
func (k *Keys) Authenticate(r *http.Request) (string, bool) {
	auth := r.Header.Get("Authorization")
	scheme, token, ok := strings.Cut(auth, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 256 {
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

type ctxKeyID struct{}

// KeyID returns the authenticated key ID from the request context.
func KeyID(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyID{}).(string)
	return v
}

// RequireKey wraps h with bearer-key authentication. With no keys configured
// the extraction API fails closed with 503.
func (k *Keys) RequireKey(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !k.Configured() {
			httpx.WriteError(w, r, httpx.Unavailable("extraction is not configured (EXTRACTION_API_KEYS is empty)", nil))
			return
		}
		id, ok := k.Authenticate(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="streamscale-extraction"`)
			httpx.WriteError(w, r, httpx.NewError(http.StatusUnauthorized, httpx.CodeUnauthorized,
				"a valid API key is required (Authorization: Bearer <key>)"))
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxKeyID{}, id)))
	}
}

// SubmitLimiter limits submissions per API key per minute.
type SubmitLimiter interface {
	Allow(ctx context.Context, keyID string) (bool, time.Duration)
}

// RedisSubmitLimiter is a fixed one-minute window in Redis. Redis is optional:
// when it fails, submissions are allowed and a warning is logged at most once
// per minute (an optional dependency must not block the write path).
type RedisSubmitLimiter struct {
	Client    redis.UniversalClient
	PerMinute int
	Log       *slog.Logger
	Now       func() time.Time

	lastWarn atomic.Int64
}

func (l *RedisSubmitLimiter) Allow(ctx context.Context, keyID string) (bool, time.Duration) {
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	minute := now.Unix() / 60
	key := "ss:api:rl:key:" + keyID + ":" + strconv.FormatInt(minute, 10)
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	pipe := l.Client.TxPipeline()
	incr := pipe.Incr(cctx, key)
	pipe.Expire(cctx, key, 2*time.Minute)
	if _, err := pipe.Exec(cctx); err != nil {
		if last := l.lastWarn.Load(); now.Unix()-last >= 60 && l.lastWarn.CompareAndSwap(last, now.Unix()) && l.Log != nil {
			l.Log.Warn("submission rate limiter: redis unavailable, allowing", "err", err)
		}
		return true, 0
	}
	if incr.Val() > int64(l.PerMinute) {
		return false, time.Duration(60-now.Unix()%60) * time.Second
	}
	return true, 0
}

// NoLimit allows everything (Redis disabled).
type NoLimit struct{}

func (NoLimit) Allow(context.Context, string) (bool, time.Duration) { return true, 0 }
