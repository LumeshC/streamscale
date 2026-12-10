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

// Available lists the features this release can run.
var Available = contract.Features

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
		default:
			errs = append(errs, httpx.FieldError{Field: name,
				Reason: "must be one of " + strings.Join(Available, ", ")})
		}
	}
	hasSchema := len(req.Schema) > 0 && string(req.Schema) != "null"
	switch {
	case seen[contract.FeatureStructured] && !hasSchema:
		errs = append(errs, httpx.FieldError{Field: field + "schema",
			Reason: "is required with the structured feature: the JSON Schema of the data to extract"})
	case hasSchema && !seen[contract.FeatureStructured]:
		errs = append(errs, httpx.FieldError{Field: field + "schema", Reason: "is only used by the structured feature"})
	case hasSchema:
		canon, problems := ValidateUserSchema(req.Schema)
		for _, p := range problems {
			errs = append(errs, httpx.FieldError{Field: field + "schema", Reason: p})
		}
		if canon != nil {
			opts.Schema = canon
			opts.SchemaHash, _ = contract.SchemaHash(canon)
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return opts, nil
}
