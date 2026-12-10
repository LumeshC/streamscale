// Package contract holds the versioned Phase 9 AI contracts: topics, features,
// Kafka messages and the stored job options. The JSON Schemas in schemas/v1 are
// the single source of truth shared with the Python intelligence worker.
package contract

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// SchemaVersion is the Kafka message schema version for intelligence topics.
const SchemaVersion = 1

// OptionsVersion is the version of extraction_jobs.ai_options documents.
const OptionsVersion = 1

// Topics.
const (
	TopicRequests = "intelligence.requests"
	TopicEvents   = "intelligence.events"
	TopicDLQ      = "intelligence.dlq"
)

// Message types.
const (
	TypeRequest      = "intelligence.request"
	TypeRunSucceeded = "intelligence.run_succeeded"
	TypeRunFailed    = "intelligence.run_failed"
)

// Features.
const (
	FeatureSummary        = "summary"
	FeatureEntities       = "entities"
	FeatureClassification = "classification"
	FeatureTopics         = "topics"
	FeatureKeywords       = "keywords"
	FeatureStructured     = "structured"
	FeatureEmbeddings     = "embeddings"
)

// Features lists every feature in display order.
var Features = []string{FeatureSummary, FeatureEntities, FeatureClassification, FeatureTopics,
	FeatureKeywords, FeatureStructured, FeatureEmbeddings}

// Run statuses.
const (
	RunQueued    = "queued"
	RunRunning   = "running"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunSkipped   = "skipped"
)

// Options is extraction_jobs.ai_options.
type Options struct {
	Version    int             `json:"version"`
	Features   []string        `json:"features"`
	Schema     json.RawMessage `json:"schema,omitempty"`
	SchemaHash string          `json:"schema_hash,omitempty"`
}

// Merge returns o with the features of other added (order kept, no duplicates).
// A schema in other replaces o's schema.
func (o Options) Merge(other Options) Options {
	out := Options{Version: OptionsVersion, Features: slices.Clone(o.Features), Schema: o.Schema, SchemaHash: o.SchemaHash}
	for _, f := range other.Features {
		if !slices.Contains(out.Features, f) {
			out.Features = append(out.Features, f)
		}
	}
	if len(other.Schema) > 0 {
		out.Schema, out.SchemaHash = other.Schema, other.SchemaHash
	}
	return out
}

// Request asks the worker to run the job's AI features for one source.
type Request struct {
	SchemaVersion int       `json:"schema_version"`
	MessageType   string    `json:"message_type"`
	MessageID     string    `json:"message_id"`
	ProducedAt    time.Time `json:"produced_at"`
	JobID         string    `json:"job_id"`
	SourceID      string    `json:"source_id"`
	RequestID     *string   `json:"request_id"`
}

// RunError is the error of a failed run.
type RunError struct {
	Code    string `json:"code"`
	Class   string `json:"class"`
	Message string `json:"message"`
}

// RunEvent reports one terminal AI run.
type RunEvent struct {
	SchemaVersion int       `json:"schema_version"`
	MessageType   string    `json:"message_type"`
	MessageID     string    `json:"message_id"`
	ProducedAt    time.Time `json:"produced_at"`
	JobID         string    `json:"job_id"`
	SourceID      string    `json:"source_id"`
	RunID         string    `json:"run_id"`
	Feature       string    `json:"feature"`
	Status        string    `json:"status"`
	Attempts      int       `json:"attempts"`
	Provider      string    `json:"provider"`
	Model         string    `json:"model"`
	InputTokens   int64     `json:"input_tokens"`
	OutputTokens  int64     `json:"output_tokens"`
	Error         *RunError `json:"error"`
}

// namespace is the fixed UUIDv5 namespace for intelligence message IDs.
var namespace = uuid.MustParse("b7d0e4a1-3c55-4f0e-8d2a-6e9f1c2b3a40")

// MessageID returns a deterministic message ID from its parts.
func MessageID(parts ...string) string {
	var b bytes.Buffer
	for i, p := range parts {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(p)
	}
	return uuid.NewSHA1(namespace, b.Bytes()).String()
}

// NewRequest builds a request message. batchID identifies one POST …/ai call, so a
// repeated call is a new message (the worker deduplicates runs, not messages).
func NewRequest(jobID, sourceID, batchID, requestID string, now time.Time) Request {
	r := Request{SchemaVersion: SchemaVersion, MessageType: TypeRequest,
		MessageID: MessageID(sourceID, batchID, TypeRequest), ProducedAt: now.UTC(), JobID: jobID, SourceID: sourceID}
	if requestID != "" {
		r.RequestID = &requestID
	}
	return r
}

// SchemaHash is the canonical hash of a user JSON Schema (compact JSON, sorted keys).
func SchemaHash(schema json.RawMessage) (string, error) {
	var v any
	if err := json.Unmarshal(schema, &v); err != nil {
		return "", err
	}
	canon, err := json.Marshal(v) // encoding/json sorts map keys
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canon)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

//go:embed schemas/v1/*.json
var schemaFS embed.FS

const schemaBase = "https://schemas.streamscale.dev/intelligence/v1/"

// Schema names (file stems in schemas/v1).
const (
	SchemaRequest  = "request"
	SchemaRunEvent = "run_event"
	SchemaOptions  = "ai_options"
)

var (
	compileOnce sync.Once
	compiled    map[string]*jsonschema.Schema
	compileErr  error
)

func compileAll() {
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	names := []string{SchemaRequest, SchemaRunEvent, SchemaOptions}
	compiled = map[string]*jsonschema.Schema{}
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
	for _, n := range names {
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
