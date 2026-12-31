package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"time"
)

type ctxKey int

const requestIDKey ctxKey = 1

// HeaderRequestID is accepted from clients (if well-formed) and always echoed.
const HeaderRequestID = "X-Request-ID"

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// RequestID returns the request's ID, or "" outside a request.
func RequestID(ctx context.Context) string {
	v, _ := ctx.Value(requestIDKey).(string)
	return v
}

// Chain wraps h with the standard middleware, outermost first:
// request ID → access log → panic recovery → timeout.
func Chain(h http.Handler, log *slog.Logger, timeout time.Duration) http.Handler {
	return ChainSkipTimeout(h, log, timeout, nil)
}

// ChainSkipTimeout is Chain, except requests for which skip returns true get
// no global deadline (they must apply their own, e.g. artifact downloads).
func ChainSkipTimeout(h http.Handler, log *slog.Logger, timeout time.Duration, skip func(*http.Request) bool) http.Handler {
	return withRequestID(withAccessLog(withRecover(withTimeout(h, timeout, skip), log), log))
}

func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(HeaderRequestID)
		if !validRequestID.MatchString(id) {
			id = newID()
		}
		w.Header().Set(HeaderRequestID, id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey, id)))
	})
}

// recorder captures status/bytes and the APIError (if any) for the access log.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int
	err    *APIError
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

// Unwrap lets http.ResponseController reach the underlying writer (used to
// extend the write deadline for long downloads).
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// queryName is what our own parameter names look like. Anything else is the client's text.
var queryName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

const maxLoggedParams = 20

// redactQuery keeps the names of a query's parameters and drops their values: search terms, tokens and
// addresses do not belong in a log (P2-5). It never fails, so a malformed query is redacted too.
func redactQuery(raw string) string {
	if raw == "" {
		return ""
	}
	var out []string
	for part := range strings.SplitSeq(raw, "&") {
		if part == "" {
			continue
		}
		if len(out) == maxLoggedParams {
			out = append(out, "...")
			break
		}
		name, _, hasValue := strings.Cut(part, "=")
		if !hasValue || !queryName.MatchString(name) {
			name = "?"
		}
		out = append(out, name+"=*")
	}
	return strings.Join(out, "&")
}

func withAccessLog(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		attrs := []any{
			"request_id", RequestID(r.Context()),
			"method", r.Method,
			"path", r.URL.Path,
			"query", redactQuery(r.URL.RawQuery),
			"status", rec.status,
			"bytes", rec.bytes,
			"duration_ms", float64(time.Since(start).Microseconds()) / 1000,
		}
		level := slog.LevelInfo
		if rec.err != nil {
			attrs = append(attrs, "error_code", rec.err.Code)
			if rec.err.cause != nil {
				attrs = append(attrs, "err", rec.err.cause.Error())
			}
			if rec.status >= 500 {
				level = slog.LevelError
			} else {
				level = slog.LevelWarn
			}
		}
		log.Log(r.Context(), level, "request", attrs...)
	})
}

func withRecover(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				log.Error("panic", "request_id", RequestID(r.Context()), "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				WriteError(w, r, fmt.Errorf("panic: %v", p))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// withTimeout gives every request a context deadline. Handlers pass the
// context to PostgreSQL/Redis, so a slow query is canceled server-side and
// surfaces as a 504 envelope (see FromError) rather than a hung connection.
func withTimeout(next http.Handler, d time.Duration, skip func(*http.Request) bool) http.Handler {
	if d <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if skip != nil && skip(r) {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), d)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func newID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
