package extraction

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/segmentio/kafka-go"
)

// Publisher sends messages to Kafka.
type Publisher interface {
	Publish(ctx context.Context, msgs []Outgoing) error
	Close() error
}

// KafkaPublisher uses one kafka-go Writer for all extraction topics with
// acks=all (each message names its topic). Topics are never auto-created.
type KafkaPublisher struct{ w *kafka.Writer }

// NewKafkaPublisher builds a publisher with bounded write time.
func NewKafkaPublisher(brokers []string, timeout time.Duration) *KafkaPublisher {
	return &KafkaPublisher{w: &kafka.Writer{
		Addr:                   kafka.TCP(brokers...),
		Transport:              conn.KafkaTransport(),
		Balancer:               &kafka.Hash{},
		RequiredAcks:           kafka.RequireAll,
		AllowAutoTopicCreation: false,
		BatchTimeout:           5 * time.Millisecond,
		WriteTimeout:           timeout,
		ReadTimeout:            timeout,
		MaxAttempts:            3,
	}}
}

func (p *KafkaPublisher) Publish(ctx context.Context, msgs []Outgoing) error {
	if len(msgs) == 0 {
		return nil
	}
	km := make([]kafka.Message, len(msgs))
	for i, m := range msgs {
		hs := make([]kafka.Header, 0, len(m.Headers))
		for k, v := range m.Headers {
			hs = append(hs, kafka.Header{Key: k, Value: []byte(v)})
		}
		km[i] = kafka.Message{Topic: m.Topic, Key: []byte(m.Key), Value: m.Value, Headers: hs}
	}
	return p.w.WriteMessages(ctx, km...)
}

func (p *KafkaPublisher) Close() error { return p.w.Close() }

// ErrObjectNotFound means the object key does not exist.
var ErrObjectNotFound = errors.New("object not found")

// Objects reads stored artifacts.
type Objects interface {
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
	DeletePrefix(ctx context.Context, prefix string) error
	// DeleteExcept removes every object under prefix plus the extra keys, except those in
	// keep (Phase 10: objects still referenced by another job's result).
	DeleteExcept(ctx context.Context, prefix string, extra []string, keep map[string]bool) error
	// DeleteKeys removes exactly these objects (Phase 10.2 cleanup); missing keys are fine.
	DeleteKeys(ctx context.Context, keys []string) error
	Size(ctx context.Context, key string) (int64, error)
	Ping(ctx context.Context) error
}

// S3Objects reads from an S3-compatible bucket (MinIO locally, AWS S3 later).
type S3Objects struct {
	c      *minio.Client
	bucket string
}

// NewS3Objects creates a client; it does not dial until first use.
func NewS3Objects(endpoint, region, bucket, accessKey, secretKey string, useTLS, pathStyle bool) (*S3Objects, error) {
	lookup := minio.BucketLookupAuto
	if pathStyle {
		lookup = minio.BucketLookupPath
	}
	c, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure:       useTLS,
		Region:       region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, err
	}
	return &S3Objects{c: c, bucket: bucket}, nil
}

func isNoSuchKey(err error) bool {
	resp := minio.ToErrorResponse(err)
	return resp.Code == "NoSuchKey" || resp.Code == "NotFound" || resp.StatusCode == 404
}

func (s *S3Objects) Size(ctx context.Context, key string) (int64, error) {
	info, err := s.c.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		if isNoSuchKey(err) {
			return 0, ErrObjectNotFound
		}
		return 0, err
	}
	return info.Size, nil
}

func (s *S3Objects) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	size, err := s.Size(ctx, key)
	if err != nil {
		return nil, 0, err
	}
	obj, err := s.c.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, err
	}
	return obj, size, nil
}

// DeletePrefix removes every object under prefix (Phase 8 job deletion).
func (s *S3Objects) DeletePrefix(ctx context.Context, prefix string) error {
	objs := s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true})
	keys := make(chan minio.ObjectInfo)
	var listErr error
	go func() {
		defer close(keys)
		for o := range objs {
			if o.Err != nil {
				listErr = o.Err // a partial listing must not look like a complete delete
				return
			}
			select {
			case keys <- o:
			case <-ctx.Done():
				return
			}
		}
	}()
	var rmErr error
	for e := range s.c.RemoveObjects(ctx, s.bucket, keys, minio.RemoveObjectsOptions{}) {
		if e.Err != nil && rmErr == nil {
			rmErr = e.Err
		}
	}
	if listErr != nil {
		return listErr
	}
	if rmErr != nil {
		return rmErr
	}
	return ctx.Err()
}

func (s *S3Objects) DeleteKeys(ctx context.Context, keys []string) error {
	ch := make(chan minio.ObjectInfo)
	go func() {
		defer close(ch)
		for _, k := range keys {
			select {
			case ch <- minio.ObjectInfo{Key: k}:
			case <-ctx.Done():
				return
			}
		}
	}()
	var rmErr error
	for e := range s.c.RemoveObjects(ctx, s.bucket, ch, minio.RemoveObjectsOptions{}) {
		if e.Err != nil && rmErr == nil {
			rmErr = e.Err
		}
	}
	if rmErr != nil {
		return rmErr
	}
	return ctx.Err()
}

func (s *S3Objects) DeleteExcept(ctx context.Context, prefix string, extra []string, keep map[string]bool) error {
	objs := s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true})
	keys := make(chan minio.ObjectInfo)
	var listErr error
	go func() {
		defer close(keys)
		send := func(k string) bool {
			if keep[k] {
				return true
			}
			select {
			case keys <- minio.ObjectInfo{Key: k}:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for o := range objs {
			if o.Err != nil {
				listErr = o.Err
				return
			}
			if !send(o.Key) {
				return
			}
		}
		for _, k := range extra {
			if !strings.HasPrefix(k, prefix) && !send(k) {
				return
			}
		}
	}()
	var rmErr error
	for e := range s.c.RemoveObjects(ctx, s.bucket, keys, minio.RemoveObjectsOptions{}) {
		if e.Err != nil && rmErr == nil {
			rmErr = e.Err
		}
	}
	if listErr != nil {
		return listErr
	}
	if rmErr != nil {
		return rmErr
	}
	return ctx.Err()
}

func (s *S3Objects) Ping(ctx context.Context) error {
	ok, err := s.c.BucketExists(ctx, s.bucket)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("bucket does not exist")
	}
	return nil
}
