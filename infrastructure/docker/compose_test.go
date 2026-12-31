// Package docker holds tests for the Compose file of the local stack.
package docker

import (
	"os"
	"regexp"
	"testing"

	"gopkg.in/yaml.v3"
)

// P2-5: every published port answers only this computer, unless .env opens it.
var localPort = regexp.MustCompile(`^(127\.0\.0\.1|\$\{[A-Z_]+_BIND_ADDR:-127\.0\.0\.1\}):\d+:\d+$`)

func TestPublishedPortsAreLocal(t *testing.T) {
	b, err := os.ReadFile("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Services map[string]struct {
			Ports       []any  `yaml:"ports"`
			NetworkMode string `yaml:"network_mode"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for name, s := range file.Services {
		if s.NetworkMode == "host" {
			t.Errorf("%s uses the host's network: all its ports are open", name)
		}
		for _, p := range s.Ports {
			seen++
			// The long form (a mapping) is refused too: this test cannot judge it.
			if text, ok := p.(string); !ok || !localPort.MatchString(text) {
				t.Errorf("%s publishes %v on every network: start it with 127.0.0.1: or ${NAME_BIND_ADDR:-127.0.0.1}:", name, p)
			}
		}
	}
	if seen < 10 {
		t.Fatalf("only %d published ports found: is the file still read correctly?", seen)
	}
}
