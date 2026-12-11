package e2e_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/segmentio/kafka-go"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/LumeshC/streamscale/pkg/ktopic"
)

// The services create their topics at startup. Kafka 4 removed old protocol versions, and the
// first live upgrade to 4.3.2 stopped every service at this step (2026-12-11), so both the
// Kafka in use and the one before it are tested with the plain apache/kafka image.
func TestEnsureTopicsOnKafka(t *testing.T) {
	for _, image := range []string{"apache/kafka:3.8.0", "apache/kafka:4.3.2"} {
		t.Run(image, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			// The broker must advertise the port the client uses, so pick a free one first.
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
			_ = l.Close()
			broker := "localhost:" + port
			kc, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
				ContainerRequest: testcontainers.ContainerRequest{
					Image:        image,
					ExposedPorts: []string{"9092/tcp"},
					HostConfigModifier: func(h *container.HostConfig) {
						h.PortBindings = network.PortMap{network.MustParsePort("9092/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: port}}}
					},
					Env: map[string]string{
						"KAFKA_NODE_ID": "1", "KAFKA_PROCESS_ROLES": "broker,controller",
						"KAFKA_LISTENERS":                        "PLAINTEXT://0.0.0.0:9092,CONTROLLER://127.0.0.1:9093",
						"KAFKA_ADVERTISED_LISTENERS":             "PLAINTEXT://" + broker,
						"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":   "CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT",
						"KAFKA_CONTROLLER_LISTENER_NAMES":        "CONTROLLER",
						"KAFKA_CONTROLLER_QUORUM_VOTERS":         "1@127.0.0.1:9093",
						"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR": "1",
						"KAFKA_AUTO_CREATE_TOPICS_ENABLE":        "false",
					},
					WaitingFor: wait.ForLog("Kafka Server started").WithStartupTimeout(90 * time.Second),
				},
				Started: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = kc.Terminate(context.Background()) })
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			topics := map[string]int{"events": 3, "events.dlq": 2}
			for round := 1; round <= 2; round++ { // creates, then finds them already there
				short, stop := context.WithTimeout(ctx, 20*time.Second)
				err := ktopic.EnsureMany(short, []string{broker}, topics, log)
				stop()
				if err != nil {
					t.Fatalf("round %d: %v", round, err)
				}
			}
			md, err := (&kafka.Client{Addr: kafka.TCP(broker)}).Metadata(ctx, &kafka.MetadataRequest{Topics: []string{"events", "events.dlq"}})
			if err != nil {
				t.Fatal(err)
			}
			for _, tp := range md.Topics {
				if tp.Error != nil || len(tp.Partitions) != topics[tp.Name] {
					t.Errorf("%s: %d partitions, error %v; want %d", tp.Name, len(tp.Partitions), tp.Error, topics[tp.Name])
				}
			}
		})
	}
}
