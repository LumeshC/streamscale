package e2e_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/redis/go-redis/v9"
	"github.com/segmentio/kafka-go"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/LumeshC/streamscale/pkg/ktopic"
)

// testCerts returns a CA and a server certificate and key for localhost (PEM).
func testCerts(t *testing.T) (ca, cert, key []byte) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	block := func(typ string, b []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: b}) }
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"}, IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	must(err)
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		NotBefore:   time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caTmpl, &k.PublicKey, caKey)
	must(err)
	kDER, err := x509.MarshalPKCS8PrivateKey(k)
	must(err)
	return block("CERTIFICATE", caDER), block("CERTIFICATE", der), block("PRIVATE KEY", kDER)
}

// TestSecureConnections uses the shared settings against a Kafka broker that requires TLS and a
// SCRAM login, and a Redis that requires TLS and a password.
func TestSecureConnections(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	ca, cert, key := testCerts(t)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	file := func(b []byte, path string) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{Reader: bytes.NewReader(b), ContainerFilePath: path, FileMode: 0o644}
	}
	start := func(r testcontainers.ContainerRequest) testcontainers.Container {
		t.Helper()
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{ContainerRequest: r, Started: true})
		if c != nil {
			t.Cleanup(func() { _ = c.Terminate(context.Background()) })
		}
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	// The broker must advertise the port the client uses, so pick a free one first.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	_ = l.Close()
	const user, password = "streamscale", "e2e-only-password"
	kc := start(testcontainers.ContainerRequest{
		Image: "apache/kafka:4.3.2", ExposedPorts: []string{"9094/tcp"},
		HostConfigModifier: func(h *container.HostConfig) {
			h.PortBindings = network.PortMap{network.MustParsePort("9094/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: port}}}
		},
		Files: []testcontainers.ContainerFile{file(append(append([]byte{}, key...), cert...), "/certs/server.pem"), file(ca, "/certs/ca.pem")},
		Env: map[string]string{
			"KAFKA_NODE_ID": "1", "KAFKA_PROCESS_ROLES": "broker,controller",
			"KAFKA_LISTENERS":                                               "INTERNAL://127.0.0.1:9092,CONTROLLER://127.0.0.1:9093,SECURE://0.0.0.0:9094",
			"KAFKA_ADVERTISED_LISTENERS":                                    "INTERNAL://127.0.0.1:9092,SECURE://localhost:" + port,
			"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":                          "INTERNAL:PLAINTEXT,CONTROLLER:PLAINTEXT,SECURE:SASL_SSL",
			"KAFKA_INTER_BROKER_LISTENER_NAME":                              "INTERNAL",
			"KAFKA_CONTROLLER_LISTENER_NAMES":                               "CONTROLLER",
			"KAFKA_CONTROLLER_QUORUM_VOTERS":                                "1@127.0.0.1:9093",
			"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":                        "1",
			"KAFKA_SSL_KEYSTORE_TYPE":                                       "PEM",
			"KAFKA_SSL_KEYSTORE_LOCATION":                                   "/certs/server.pem",
			"KAFKA_SSL_TRUSTSTORE_TYPE":                                     "PEM",
			"KAFKA_SSL_TRUSTSTORE_LOCATION":                                 "/certs/ca.pem",
			"KAFKA_LISTENER_NAME_SECURE_SASL_ENABLED_MECHANISMS":            "SCRAM-SHA-512",
			"KAFKA_LISTENER_NAME_SECURE_SCRAM___SHA___512_SASL_JAAS_CONFIG": "org.apache.kafka.common.security.scram.ScramLoginModule required;",
		},
		WaitingFor: wait.ForLog("Kafka Server started").WithStartupTimeout(90 * time.Second),
	})
	code, out, err := kc.Exec(ctx, []string{"/opt/kafka/bin/kafka-configs.sh", "--bootstrap-server", "127.0.0.1:9092", "--alter",
		"--add-config", "SCRAM-SHA-512=[password=" + password + "]", "--entity-type", "users", "--entity-name", user})
	if err != nil || code != 0 {
		t.Fatalf("create user: %v %d %v", err, code, out)
	}
	rc := start(testcontainers.ContainerRequest{
		Image: "redis:7.4.12-alpine3.22", ExposedPorts: []string{"6379/tcp"},
		Files: []testcontainers.ContainerFile{file(cert, "/certs/cert.pem"), file(key, "/certs/key.pem"), file(ca, "/certs/ca.pem")},
		Cmd: []string{"redis-server", "--port", "0", "--tls-port", "6379", "--tls-cert-file", "/certs/cert.pem", "--tls-key-file", "/certs/key.pem",
			"--tls-ca-cert-file", "/certs/ca.pem", "--tls-auth-clients", "no", "--requirepass", password},
		WaitingFor: wait.ForLog("Ready to accept connections"),
	})
	rp, err := rc.MappedPort(ctx, "6379/tcp")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { // runs after t.Setenv restored the environment
		if err := conn.Init(); err != nil {
			t.Error(err)
		}
	})
	configure := func(pw string) {
		t.Helper()
		for k, v := range map[string]string{"KAFKA_TLS": "true", "KAFKA_TLS_CA_FILE": caFile, "KAFKA_SASL_MECHANISM": "SCRAM-SHA-512",
			"KAFKA_SASL_USERNAME": user, "KAFKA_SASL_PASSWORD": pw, "REDIS_TLS": "true", "REDIS_TLS_CA_FILE": caFile} {
			t.Setenv(k, v)
		}
		if err := conn.Init(); err != nil {
			t.Fatal(err)
		}
	}
	broker := "localhost:" + port
	ping := func(pw string) error {
		c := redis.NewClient(conn.Redis(&redis.Options{Addr: "localhost:" + rp.Port(), Password: pw, MaxRetries: -1}))
		defer c.Close()
		return c.Ping(ctx).Err()
	}

	configure(password)
	if err := ktopic.Ensure(ctx, []string{broker}, "secure", 1, quietLog()); err != nil {
		t.Fatal(err)
	}
	w := &kafka.Writer{Addr: kafka.TCP(broker), Topic: "secure", Transport: conn.KafkaTransport(), BatchTimeout: 5 * time.Millisecond}
	defer w.Close()
	if err := w.WriteMessages(ctx, kafka.Message{Value: []byte("hello")}); err != nil {
		t.Fatal(err)
	}
	r := kafka.NewReader(kafka.ReaderConfig{Brokers: []string{broker}, GroupID: "g", Topic: "secure", Dialer: conn.KafkaDialer(),
		StartOffset: kafka.FirstOffset})
	defer r.Close()
	if m, err := r.ReadMessage(ctx); err != nil || string(m.Value) != "hello" {
		t.Fatalf("read %q %v", m.Value, err)
	}
	if err := ping(password); err != nil {
		t.Fatalf("redis: %v", err)
	}

	// Wrong passwords and plain connections are refused.
	if ping("wrong") == nil {
		t.Fatal("redis accepted a wrong password")
	}
	configure("wrong")
	if c, err := conn.KafkaDialer().DialContext(ctx, "tcp", broker); err == nil {
		_ = c.Close()
		t.Fatal("kafka accepted a wrong password")
	}
	if c, err := (&kafka.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", broker); err == nil {
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		_, perr := c.ReadPartitions("secure")
		_ = c.Close()
		if perr == nil {
			t.Fatal("kafka accepted a plain connection")
		}
	}
}
