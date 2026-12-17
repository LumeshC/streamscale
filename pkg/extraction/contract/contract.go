// Package contract holds the versioned Phase 7 extraction contracts: Kafka
// message types, statuses, error classes and the error catalog. The JSON
// Schemas in schemas/v1 are the single source of truth shared with the Python
// worker; Go types here must validate against them (see contract_test.go).
package contract

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// SchemaVersion is the Kafka message schema version for extraction topics.
const SchemaVersion = 1

// ResultSchemaVersion is the stored/served result document version.
const ResultSchemaVersion = "extraction-result/1"

// Default topic names (H1).
const (
	TopicJobs  = "extraction.jobs"
	TopicRetry = "extraction.retry"
	// Phase 12.1: sources that look like documents, for workers with more memory.
	TopicDocuments      = "extraction.documents"
	TopicDocumentsRetry = "extraction.documents.retry"
	TopicCompleted      = "extraction.completed"
	TopicFailed         = "extraction.failed"
	TopicProcessed      = "extraction.processed"
	TopicDLQ            = "extraction.dlq"
)

// SiteReportCredential is the api_key_id of jobs created by a website report (Phase 13). Their failed
// pages are findings, not extraction failures: no dead letters, separate metrics. No API key can have
// an ID with a colon. Must equal SITE_REPORT_CREDENTIAL in the worker's contract.py.
const SiteReportCredential = "internal:site-report"

// Message types.
const (
	TypeJob              = "extraction.job"
	TypeAttemptSucceeded = "extraction.attempt_succeeded"
	TypeAttemptFailed    = "extraction.attempt_failed"
	TypeSourceProcessed  = "extraction.source_processed"
)

// Error classes (same names as stream-processor/internal/classify).
const (
	ClassMalformed = "malformed"
	ClassPermanent = "permanent"
	ClassTransient = "transient"
)

// Source statuses.
const (
	SourcePendingDispatch = "pending_dispatch"
	SourceQueued          = "queued"
	SourceRunning         = "running"
	SourceRetryScheduled  = "retry_scheduled"
	SourceSucceeded       = "succeeded"
	SourceFailed          = "failed"
	SourceCancelled       = "cancelled" // Phase 8: job being deleted
	SourceWaiting         = "waiting"   // Phase 10: joined to an in-flight extraction of the same document
)

// Job statuses.
const (
	JobQueued             = "queued"
	JobRunning            = "running"
	JobSucceeded          = "succeeded"
	JobPartiallySucceeded = "partially_succeeded"
	JobFailed             = "failed"
)

// Profiles and render modes accepted at submission.
var (
	Profiles    = []string{"auto", "generic", "news", "ecommerce"}
	RenderModes = []string{"auto", "never", "always"}
)

// messageNamespace is the fixed UUIDv5 namespace for deterministic message IDs.
var messageNamespace = uuid.MustParse("6f3c1d52-8a0e-4b7e-9a35-1c2d7e0f9b44")

// MessageID returns the deterministic message ID for (source, attempt, type),
// so redelivered or re-dispatched messages carry the same ID (H4).
func MessageID(sourceID string, attempt int, messageType string) string {
	return uuid.NewSHA1(messageNamespace, []byte(sourceID+":"+strconv.Itoa(attempt)+":"+messageType)).String()
}

// Envelope is common to every extraction message.
type Envelope struct {
	SchemaVersion int       `json:"schema_version"`
	MessageType   string    `json:"message_type"`
	MessageID     string    `json:"message_id"`
	ProducedAt    time.Time `json:"produced_at"`
	JobID         string    `json:"job_id"`
	SourceID      string    `json:"source_id"`
	Attempt       int       `json:"attempt"`
	RequestID     *string   `json:"request_id"`
}

// NewEnvelope fills the envelope with a deterministic message ID.
func NewEnvelope(messageType, jobID, sourceID string, attempt int, requestID string, now time.Time) Envelope {
	var rid *string
	if requestID != "" {
		rid = &requestID
	}
	return Envelope{
		SchemaVersion: SchemaVersion,
		MessageType:   messageType,
		MessageID:     MessageID(sourceID, attempt, messageType),
		ProducedAt:    now.UTC(),
		JobID:         jobID,
		SourceID:      sourceID,
		Attempt:       attempt,
		RequestID:     rid,
	}
}

// Options are per-job connector options.
type Options struct {
	OCR bool `json:"ocr"`
	// Measure asks for the load time instead of the content. Only website reports may (Phase 15.1).
	Measure bool `json:"measure,omitempty"`
}

// ErrorRef is a short error reference (retry messages).
type ErrorRef struct {
	Code  string `json:"code"`
	Class string `json:"class"`
}

// Error is a full error object.
type Error struct {
	Code      string `json:"code"`
	Class     string `json:"class"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// JobMessage is published to extraction.jobs or extraction.documents (and to their retry topics
// with NotBefore set).
type JobMessage struct {
	Envelope
	URL           string     `json:"url"`
	NormalizedURL string     `json:"normalized_url"`
	Profile       string     `json:"profile"`
	RenderMode    string     `json:"render_mode"`
	Options       Options    `json:"options"`
	MaxAttempts   int        `json:"max_attempts"`
	SubmittedAt   time.Time  `json:"submitted_at"`
	APIKeyID      string     `json:"api_key_id"`
	NotBefore     *time.Time `json:"not_before,omitempty"`
	PreviousError *ErrorRef  `json:"previous_error,omitempty"`
}

// AttemptFailed is published to extraction.failed.
type AttemptFailed struct {
	Envelope
	Error         Error      `json:"error"`
	WillRetry     bool       `json:"will_retry"`
	NextAttemptAt *time.Time `json:"next_attempt_at"`
	HTTPStatus    *int       `json:"http_status"`
}

// SourceProcessed is published to extraction.processed (one terminal event per source).
type SourceProcessed struct {
	Envelope
	FinalStatus string  `json:"final_status"`
	ResultRef   *string `json:"result_ref"`
	Error       *Error  `json:"error"`
	Attempts    int     `json:"attempts"`
	JobStatus   string  `json:"job_status"`
}

// DecodeJob parses and version-checks a job message.
func DecodeJob(b []byte) (JobMessage, error) {
	var m JobMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("decode job: %w", err)
	}
	if m.SchemaVersion != SchemaVersion {
		return m, fmt.Errorf("unsupported schema_version %d", m.SchemaVersion)
	}
	return m, nil
}

// JobStatusFor derives the job status from source counts (G1).
func JobStatusFor(total, started, succeeded, failed int) string {
	switch {
	case succeeded+failed == total && failed == 0:
		return JobSucceeded
	case succeeded+failed == total && succeeded == 0:
		return JobFailed
	case succeeded+failed == total:
		return JobPartiallySucceeded
	case started > 0 || succeeded+failed > 0:
		return JobRunning
	default:
		return JobQueued
	}
}

// RetryDelay is min(base*4^(attempt-1), max), before jitter (H5). attempt is
// the attempt that just failed (1-based).
func RetryDelay(attempt int, base, max time.Duration) time.Duration {
	d := base
	for i := 1; i < attempt; i++ {
		d *= 4
		if d >= max {
			return max
		}
	}
	if d > max {
		return max
	}
	return d
}
