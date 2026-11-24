// Package intelligence serves the Phase 9 AI routes: requesting AI features for a job,
// reading per-source AI status and outputs, and AI usage. The work itself happens in
// the intelligence-worker; this package only stores options, publishes requests and reads.
package intelligence

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/intelligence/contract"
)

// Available lists the features this release can run. structured and embeddings
// arrive in milestone 9.2.
var Available = []string{contract.FeatureSummary, contract.FeatureEntities, contract.FeatureClassification,
	contract.FeatureTopics, contract.FeatureKeywords}

// Request is the "ai" object on POST /v1/extractions and the body of POST …/ai.
type Request struct {
	Features []string        `json:"features"`
	Schema   json.RawMessage `json:"schema,omitempty"`
}

// Parse validates a request. field prefixes error field names ("ai." on submit, "" on …/ai).
func Parse(req *Request, field string) (*contract.Options, []httpx.FieldError) {
	var errs []httpx.FieldError
	if req == nil {
		return nil, nil
	}
	switch {
	case req.Features == nil:
		errs = append(errs, httpx.FieldError{Field: field + "features", Reason: "is required"})
	case len(req.Features) == 0:
		errs = append(errs, httpx.FieldError{Field: field + "features", Reason: "must list at least one feature"})
	}
	seen := map[string]bool{}
	opts := &contract.Options{Version: contract.OptionsVersion}
	for i, f := range req.Features {
		name := fmt.Sprintf("%sfeatures[%d]", field, i)
		switch {
		case slices.Contains(Available, f):
			if seen[f] {
				errs = append(errs, httpx.FieldError{Field: name, Reason: "is listed twice"})
				continue
			}
			seen[f] = true
			opts.Features = append(opts.Features, f)
		case slices.Contains(contract.Features, f):
			errs = append(errs, httpx.FieldError{Field: name, Reason: "is not available yet"})
		default:
			errs = append(errs, httpx.FieldError{Field: name,
				Reason: "must be one of " + strings.Join(Available, ", ")})
		}
	}
	if len(req.Schema) > 0 && string(req.Schema) != "null" {
		errs = append(errs, httpx.FieldError{Field: field + "schema",
			Reason: "is only used by the structured feature, which is not available yet"})
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return opts, nil
}
