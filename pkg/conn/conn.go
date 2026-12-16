// Package conn configures TLS and login for Kafka and Redis from the environment (Phase 12.1).
// Everything is off by default: plain connections, as in local development.
//
//	KAFKA_TLS, KAFKA_TLS_CA_FILE
//	KAFKA_SASL_MECHANISM (PLAIN, SCRAM-SHA-256, SCRAM-SHA-512), KAFKA_SASL_USERNAME, KAFKA_SASL_PASSWORD
//	REDIS_TLS, REDIS_TLS_CA_FILE, REDIS_USERNAME (REDIS_PASSWORD is part of each service's settings)
//
// PostgreSQL takes its TLS settings from DATABASE_URL (sslmode, sslrootcert).
package conn

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl"
	"github.com/segmentio/kafka-go/sasl/plain"
	"github.com/segmentio/kafka-go/sasl/scram"
)

type settings struct {
	kafkaTLS  *tls.Config
	kafkaSASL sasl.Mechanism
	transport *kafka.Transport // shared, so its connections are pooled
	redisTLS  *tls.Config
	redisUser string
}

// active is set once by Init, before any client is built.
var active settings

// Init reads and checks the settings. Call it first in main; an error must stop the service.
func Init() error {
	s, err := load(os.Getenv)
	if err != nil {
		return err
	}
	active = s
	return nil
}

func load(env func(string) string) (settings, error) {
	var s settings
	var err error
	if s.kafkaTLS, err = tlsConfig(env, "KAFKA_TLS"); err != nil {
		return s, err
	}
	if s.redisTLS, err = tlsConfig(env, "REDIS_TLS"); err != nil {
		return s, err
	}
	s.redisUser = env("REDIS_USERNAME")

	user, pass := env("KAFKA_SASL_USERNAME"), env("KAFKA_SASL_PASSWORD")
	mech := strings.ToUpper(strings.TrimSpace(env("KAFKA_SASL_MECHANISM")))
	if mech == "" {
		if user != "" || pass != "" {
			return s, errors.New("KAFKA_SASL_USERNAME/PASSWORD need KAFKA_SASL_MECHANISM")
		}
	} else if user == "" || pass == "" {
		return s, errors.New("KAFKA_SASL_MECHANISM needs KAFKA_SASL_USERNAME and KAFKA_SASL_PASSWORD")
	}
	switch mech {
	case "":
	case "PLAIN":
		if s.kafkaTLS == nil {
			return s, errors.New("KAFKA_SASL_MECHANISM=PLAIN sends the password as is: set KAFKA_TLS=true or use SCRAM")
		}
		s.kafkaSASL = plain.Mechanism{Username: user, Password: pass}
	case "SCRAM-SHA-256":
		s.kafkaSASL, err = scram.Mechanism(scram.SHA256, user, pass)
	case "SCRAM-SHA-512":
		s.kafkaSASL, err = scram.Mechanism(scram.SHA512, user, pass)
	default:
		return s, fmt.Errorf("KAFKA_SASL_MECHANISM %q: want PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512", mech)
	}
	if err != nil {
		return s, errors.New("KAFKA_SASL_USERNAME/PASSWORD are not valid for SCRAM")
	}
	if s.kafkaTLS != nil || s.kafkaSASL != nil {
		s.transport = &kafka.Transport{TLS: s.kafkaTLS, SASL: s.kafkaSASL}
	}
	return s, nil
}

func tlsConfig(env func(string) string, key string) (*tls.Config, error) {
	switch strings.ToLower(strings.TrimSpace(env(key))) {
	case "", "false":
		if env(key+"_CA_FILE") != "" {
			return nil, fmt.Errorf("%s_CA_FILE needs %s=true", key, key)
		}
		return nil, nil
	case "true":
	default:
		return nil, fmt.Errorf("%s must be true or false", key)
	}
	c := &tls.Config{MinVersion: tls.VersionTLS12}
	if f := env(key + "_CA_FILE"); f != "" {
		pem, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("%s_CA_FILE: %w", key, err)
		}
		c.RootCAs = x509.NewCertPool()
		if !c.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s_CA_FILE holds no PEM certificate", key)
		}
	}
	return c, nil
}

// KafkaDialer is for readers and admin connections.
func KafkaDialer() *kafka.Dialer {
	return &kafka.Dialer{Timeout: 10 * time.Second, DualStack: true, TLS: active.kafkaTLS, SASLMechanism: active.kafkaSASL}
}

// KafkaTransport is for writers and clients. nil (kafka-go's default) for plain connections.
func KafkaTransport() kafka.RoundTripper {
	if active.transport == nil {
		return nil
	}
	return active.transport
}

// Redis adds TLS and the username to o and returns it.
func Redis(o *redis.Options) *redis.Options {
	if active.redisTLS != nil {
		o.TLSConfig = active.redisTLS.Clone()
	}
	o.Username = active.redisUser
	return o
}
