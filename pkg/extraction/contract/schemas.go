package contract

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed schemas/v1/*.json
var schemaFS embed.FS

const schemaBase = "https://schemas.streamscale.dev/extraction/v1/"

// Schema names (file stems in schemas/v1).
const (
	SchemaJob              = "job"
	SchemaAttemptSucceeded = "attempt_succeeded"
	SchemaAttemptFailed    = "attempt_failed"
	SchemaSourceProcessed  = "source_processed"
	SchemaResult           = "result"
)

var (
	compileOnce sync.Once
	compiled    map[string]*jsonschema.Schema
	compileErr  error
)

func compileAll() {
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	names := []string{"common", SchemaJob, SchemaAttemptSucceeded, SchemaAttemptFailed, SchemaSourceProcessed, SchemaResult}
	for _, n := range names {
		b, err := schemaFS.ReadFile("schemas/v1/" + n + ".schema.json")
		if err != nil {
			compileErr = err
			return
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			compileErr = fmt.Errorf("%s: %w", n, err)
			return
		}
		if err := c.AddResource(schemaBase+n+".schema.json", doc); err != nil {
			compileErr = err
			return
		}
	}
	compiled = map[string]*jsonschema.Schema{}
	for _, n := range names[1:] {
		s, err := c.Compile(schemaBase + n + ".schema.json")
		if err != nil {
			compileErr = fmt.Errorf("compile %s: %w", n, err)
			return
		}
		compiled[n] = s
	}
}

// Validate checks a JSON document against a v1 schema by name.
func Validate(schema string, doc []byte) error {
	compileOnce.Do(compileAll)
	if compileErr != nil {
		return compileErr
	}
	s, ok := compiled[schema]
	if !ok {
		return fmt.Errorf("unknown schema %q", schema)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(doc))
	if err != nil {
		return fmt.Errorf("invalid json: %w", err)
	}
	return s.Validate(v)
}

// SchemaFor returns the schema name for a message type.
func SchemaFor(messageType string) string {
	switch messageType {
	case TypeJob:
		return SchemaJob
	case TypeAttemptSucceeded:
		return SchemaAttemptSucceeded
	case TypeAttemptFailed:
		return SchemaAttemptFailed
	case TypeSourceProcessed:
		return SchemaSourceProcessed
	}
	return ""
}

type catalog struct {
	Codes      map[string]string `json:"codes"`
	HTTPStatus struct {
		Transient      []int             `json:"transient"`
		PermanentNamed map[string]string `json:"permanent_named"`
	} `json:"http_status"`
}

var (
	catOnce sync.Once
	cat     catalog
)

func loadCatalog() {
	b, err := schemaFS.ReadFile("schemas/v1/error_codes.json")
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(b, &cat); err != nil {
		panic(err)
	}
}

// ClassOf returns the class for an error code, including http_<status>
// codes. Unknown codes are reported as permanent (never retried blindly).
func ClassOf(code string) string {
	catOnce.Do(loadCatalog)
	if c, ok := cat.Codes[code]; ok {
		return c
	}
	if len(code) == 8 && code[:5] == "http_" {
		n, err := strconv.Atoi(code[5:])
		if err == nil {
			for _, t := range cat.HTTPStatus.Transient {
				if t == n {
					return ClassTransient
				}
			}
			if n >= 500 {
				return ClassTransient
			}
			return ClassPermanent
		}
	}
	return ClassPermanent
}

// Codes returns the named codes in the catalog (for tests and docs).
func Codes() map[string]string {
	catOnce.Do(loadCatalog)
	out := make(map[string]string, len(cat.Codes))
	for k, v := range cat.Codes {
		out[k] = v
	}
	return out
}
