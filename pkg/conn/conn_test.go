package conn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"
)

func TestLoad(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(bad, []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	const pw = "s3cret-value"
	for name, tc := range map[string]struct {
		env     map[string]string
		wantErr string
	}{
		"plain":               {env: nil},
		"tls":                 {env: map[string]string{"KAFKA_TLS": "true", "REDIS_TLS": "true"}},
		"scram":               {env: map[string]string{"KAFKA_SASL_MECHANISM": "scram-sha-512", "KAFKA_SASL_USERNAME": "u", "KAFKA_SASL_PASSWORD": pw}},
		"plain login and tls": {env: map[string]string{"KAFKA_TLS": "true", "KAFKA_SASL_MECHANISM": "PLAIN", "KAFKA_SASL_USERNAME": "u", "KAFKA_SASL_PASSWORD": pw}},
		"plain login no tls":  {env: map[string]string{"KAFKA_SASL_MECHANISM": "PLAIN", "KAFKA_SASL_USERNAME": "u", "KAFKA_SASL_PASSWORD": pw}, wantErr: "KAFKA_TLS=true"},
		"no password":         {env: map[string]string{"KAFKA_SASL_MECHANISM": "SCRAM-SHA-256", "KAFKA_SASL_USERNAME": "u"}, wantErr: "needs"},
		"no mechanism":        {env: map[string]string{"KAFKA_SASL_PASSWORD": pw}, wantErr: "need KAFKA_SASL_MECHANISM"},
		"unknown mechanism":   {env: map[string]string{"KAFKA_SASL_MECHANISM": "X", "KAFKA_SASL_USERNAME": "u", "KAFKA_SASL_PASSWORD": pw}, wantErr: "want PLAIN"},
		"typo":                {env: map[string]string{"REDIS_TLS": "yes"}, wantErr: "true or false"},
		"ca without tls":      {env: map[string]string{"KAFKA_TLS_CA_FILE": bad}, wantErr: "needs KAFKA_TLS"},
		"bad ca":              {env: map[string]string{"KAFKA_TLS": "true", "KAFKA_TLS_CA_FILE": bad}, wantErr: "no PEM"},
	} {
		_, err := load(func(k string) string { return tc.env[k] })
		if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: %v, want %q", name, err, tc.wantErr)
		}
		if err != nil && strings.Contains(err.Error(), pw) {
			t.Errorf("%s: the error shows the password", name)
		}
	}
}

func TestDefaultsStayPlain(t *testing.T) {
	if KafkaTransport() != nil || KafkaDialer().TLS != nil || KafkaDialer().SASLMechanism != nil {
		t.Fatal("kafka must be plain without settings")
	}
	if o := Redis(&redis.Options{Addr: "x"}); o.TLSConfig != nil || o.Username != "" {
		t.Fatal("redis must be plain without settings")
	}
}
