package ktopic

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/segmentio/kafka-go"
)

func Ensure(ctx context.Context, brokers []string, topic string, partitions int, log *slog.Logger) error {
	if len(brokers) == 0 {
		return errors.New("no kafka brokers")
	}
	if partitions < 1 {
		partitions = DefaultPartitions
	}
	var last error
	for attempt := 1; attempt <= 30; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		last = create(ctx, brokers[0], topic, partitions)
		if last == nil {
			log.Info("kafka topic ready", "topic", topic, "partitions", partitions, "broker", brokers[0])
			return nil
		}
		log.Warn("waiting for kafka topic", "attempt", attempt, "err", last)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("ensure topic %s: %w", topic, last)
}

func EnsureMany(ctx context.Context, brokers []string, topics map[string]int, log *slog.Logger) error {
	for topic, parts := range topics {
		if err := Ensure(ctx, brokers, topic, parts, log); err != nil {
			return err
		}
	}
	return nil
}

// create uses kafka.Client, which agrees on a protocol version with the broker and sends the
// request to the controller. kafka.Conn.CreateTopics used a version that Kafka 4 no longer
// accepts: the broker closed the connection and the topic was never confirmed.
func create(ctx context.Context, broker, topic string, partitions int) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := &kafka.Client{Addr: kafka.TCP(broker), Timeout: 10 * time.Second, Transport: conn.KafkaTransport()}
	res, err := client.CreateTopics(ctx, &kafka.CreateTopicsRequest{Topics: []kafka.TopicConfig{{
		Topic:             topic,
		NumPartitions:     partitions,
		ReplicationFactor: 1,
	}}})
	if err != nil {
		return err
	}
	if err := res.Errors[topic]; err != nil && !alreadyExists(err) {
		return err
	}
	return nil
}

func alreadyExists(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, kafka.TopicAlreadyExists) {
		return true
	}
	if te, ok := err.(kafka.Error); ok && te == kafka.TopicAlreadyExists {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "already exists") ||
		strings.Contains(msg, "TopicAlreadyExists") ||
		strings.Contains(msg, "TOPIC_ALREADY_EXISTS")
}
