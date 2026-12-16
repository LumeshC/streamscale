package extraction

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/analytics-api/internal/intelligence"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	intelcontract "github.com/LumeshC/streamscale/pkg/intelligence/contract"
	"github.com/LumeshC/streamscale/pkg/netguard"
)

// MaxBodyBytes bounds POST /v1/extractions bodies.
const MaxBodyBytes = 256 << 10

var idempotencyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// SubmitRequest is the POST /v1/extractions body.
type SubmitRequest struct {
	URLs    []string              `json:"urls"`
	Profile *string               `json:"profile"`
	Render  *string               `json:"render"`
	Options *SubmitOptions        `json:"options"`
	AI      *intelligence.Request `json:"ai"`
	Refresh *bool                 `json:"refresh"` // Phase 10: fetch even if a fresh result exists
}

// SubmitOptions are per-job connector options.
type SubmitOptions struct {
	OCR *bool `json:"ocr"`
}

// Submission is a validated request.
type Submission struct {
	URLs           []string // as submitted (trimmed)
	NormalizedURLs []string
	Profile        string
	RenderMode     string
	Options        contract.Options
	AI             *intelcontract.Options // optional Phase 9 AI features
	Refresh        bool                   // Phase 10: always fetch (no reuse, no joining)
	IdempotencyKey string
	RequestHash    string
}

// ParseSubmission decodes and validates the request. Every problem is
// reported at once (existing details[] convention). URL values are never
// echoed back (they may contain credentials).
func ParseSubmission(r *http.Request, policy netguard.Policy, maxURLs int) (*Submission, error) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return nil, httpx.NewError(http.StatusUnsupportedMediaType, httpx.CodeUnsupportedMediaType,
			"Content-Type must be application/json")
	}
	idem := r.Header.Get("Idempotency-Key")
	if idem != "" && !idempotencyKeyPattern.MatchString(idem) {
		return nil, httpx.InvalidBody(httpx.FieldError{Field: "Idempotency-Key",
			Reason: "must be 1-128 characters of [A-Za-z0-9._:-]"})
	}

	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, MaxBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, httpx.NewError(http.StatusRequestEntityTooLarge, httpx.CodePayloadTooLarge,
				fmt.Sprintf("request body exceeds %d bytes", MaxBodyBytes))
		}
		return nil, httpx.InvalidBody(httpx.FieldError{Field: "body", Reason: "could not read request body"})
	}
	var req SubmitRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return nil, httpx.InvalidBody(httpx.FieldError{Field: "body", Reason: jsonReason(err)})
	}
	if dec.More() {
		return nil, httpx.InvalidBody(httpx.FieldError{Field: "body", Reason: "must contain a single JSON object"})
	}

	var errs []httpx.FieldError
	s := &Submission{Profile: "auto", RenderMode: "auto", IdempotencyKey: idem}
	if req.Profile != nil {
		if !slices.Contains(contract.Profiles, *req.Profile) {
			errs = append(errs, httpx.FieldError{Field: "profile", Reason: "must be one of " + strings.Join(contract.Profiles, ", ")})
		} else {
			s.Profile = *req.Profile
		}
	}
	if req.Render != nil {
		if !slices.Contains(contract.RenderModes, *req.Render) {
			errs = append(errs, httpx.FieldError{Field: "render", Reason: "must be one of " + strings.Join(contract.RenderModes, ", ")})
		} else {
			s.RenderMode = *req.Render
		}
	}
	if req.Options != nil && req.Options.OCR != nil {
		s.Options.OCR = *req.Options.OCR
	}
	if req.Refresh != nil {
		s.Refresh = *req.Refresh
	}
	if req.AI != nil {
		ai, aiErrs := intelligence.Parse(req.AI, "ai.")
		errs = append(errs, aiErrs...)
		s.AI = ai
	}

	switch {
	case req.URLs == nil:
		errs = append(errs, httpx.FieldError{Field: "urls", Reason: "is required"})
	case len(req.URLs) == 0 || len(req.URLs) > maxURLs:
		errs = append(errs, httpx.FieldError{Field: "urls", Reason: fmt.Sprintf("must contain 1 to %d URLs", maxURLs)})
	default:
		seen := map[string]int{}
		for i, raw := range req.URLs {
			field := fmt.Sprintf("urls[%d]", i)
			raw = strings.TrimSpace(raw)
			norm, err := policy.NormalizeURL(raw)
			if err != nil {
				errs = append(errs, httpx.FieldError{Field: field, Reason: URLReason(netguard.ReasonOf(err))})
				continue
			}
			if j, dup := seen[norm]; dup {
				errs = append(errs, httpx.FieldError{Field: field, Reason: fmt.Sprintf("duplicate of urls[%d]", j)})
				continue
			}
			seen[norm] = i
			s.URLs = append(s.URLs, raw)
			s.NormalizedURLs = append(s.NormalizedURLs, norm)
		}
	}
	if len(errs) > 0 {
		return nil, httpx.InvalidBody(errs...)
	}
	s.RequestHash = requestHash(s)
	return s, nil
}

func requestHash(s *Submission) string {
	// "ai" is omitted when absent, so hashes of requests without it are unchanged.
	canon, _ := json.Marshal(struct {
		URLs    []string               `json:"urls"`
		Profile string                 `json:"profile"`
		Render  string                 `json:"render"`
		Options contract.Options       `json:"options"`
		AI      *intelcontract.Options `json:"ai,omitempty"`
		Refresh bool                   `json:"refresh,omitempty"`
	}{s.NormalizedURLs, s.Profile, s.RenderMode, s.Options, s.AI, s.Refresh})
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:])
}

func jsonReason(err error) string {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	switch {
	case errors.As(err, &se):
		return fmt.Sprintf("invalid JSON at offset %d", se.Offset)
	case errors.As(err, &te):
		return fmt.Sprintf("field %q has the wrong type", te.Field)
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return "unknown field " + strings.TrimPrefix(err.Error(), "json: unknown field ")
	case errors.Is(err, io.EOF):
		return "body is empty"
	}
	return "invalid JSON"
}

// URLReason explains why an address was rejected, without repeating it.
func URLReason(reason string) string {
	switch reason {
	case netguard.ReasonTooLong:
		return "URL is too long"
	case netguard.ReasonScheme:
		return "only http and https URLs are allowed"
	case netguard.ReasonNoHost:
		return "URL has no host"
	case netguard.ReasonUserinfo:
		return "credentials in URLs are not allowed"
	case netguard.ReasonPort:
		return "port is not allowed"
	case netguard.ReasonBlockedIP:
		return "destination address is not allowed (private, loopback, link-local or reserved)"
	case netguard.ReasonNumericHost:
		return "numeric host is not a canonical IP address"
	case netguard.ReasonInternalHost:
		return "internal or single-label hostnames are not allowed"
	case netguard.ReasonInvalidHostname:
		return "hostname is not valid"
	}
	return "URL could not be parsed"
}
