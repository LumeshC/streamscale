// Package config loads egress-proxy settings from environment variables.
package config

import (
	"fmt"
	"net/netip"
	"time"

	"github.com/LumeshC/streamscale/pkg/envcfg"
	"github.com/LumeshC/streamscale/pkg/netguard"
)

type Config struct {
	ListenAddr     string
	VisitAddr      string // Phase 15.1: entrance of the measuring browser; empty: none
	HealthAddr     string
	AllowedPorts   map[int]bool
	AllowPrefixes  []netip.Prefix // TEST ONLY
	ConnectTimeout time.Duration
	RequestTimeout time.Duration
	TunnelLifetime time.Duration
	TunnelIdle     time.Duration
	MaxBytes       int64
	MaxConns       int
	DomainRPS      float64
	DomainBurst    int
	// Phase 10.3: per-domain concurrency, how long to wait for a slot, and overrides.
	DomainConcurrency int
	DomainWait        time.Duration
	DomainLimits      string
	RedisEnabled      bool
	RedisAddr         string
	RedisPassword     string
	RedisDB           int
}

func Load() (Config, error) {
	c := Config{
		ListenAddr:        envcfg.String("EGRESS_LISTEN_ADDR", ":3128"),
		VisitAddr:         envcfg.String("EGRESS_VISIT_LISTEN_ADDR", ":3129"),
		HealthAddr:        envcfg.String("EGRESS_HEALTH_ADDR", ":8083"),
		ConnectTimeout:    time.Duration(envcfg.Int("EGRESS_CONNECT_TIMEOUT_MS", 5000)) * time.Millisecond,
		RequestTimeout:    time.Duration(envcfg.Int("EGRESS_REQUEST_TIMEOUT_MS", 30000)) * time.Millisecond,
		TunnelLifetime:    time.Duration(envcfg.Int("EGRESS_TUNNEL_LIFETIME_MS", 120000)) * time.Millisecond,
		TunnelIdle:        time.Duration(envcfg.Int("EGRESS_TUNNEL_IDLE_MS", 15000)) * time.Millisecond,
		MaxBytes:          int64(envcfg.Int("EGRESS_MAX_BYTES", 52428800)),
		MaxConns:          envcfg.Int("EGRESS_MAX_CONNS", 256),
		DomainRPS:         float64(envcfg.Int("EGRESS_DOMAIN_RPS", 5)),
		DomainBurst:       envcfg.Int("EGRESS_DOMAIN_BURST", 20),
		DomainConcurrency: envcfg.Int("EGRESS_DOMAIN_CONCURRENCY", 2),
		DomainWait:        time.Duration(envcfg.Int("EGRESS_DOMAIN_WAIT_MS", 5000)) * time.Millisecond,
		DomainLimits:      envcfg.String("EGRESS_DOMAIN_LIMITS", ""),
		RedisEnabled:      envcfg.String("REDIS_ENABLED", "true") == "true",
		RedisAddr:         envcfg.String("REDIS_ADDR", "localhost:6379"),
		RedisPassword:     envcfg.String("REDIS_PASSWORD", ""),
		RedisDB:           envcfg.Int("REDIS_DB", 0),
	}
	ports, err := netguard.ParsePorts(envcfg.CSV("EXTRACTION_ALLOWED_PORTS", "80,443"))
	if err != nil {
		return c, fmt.Errorf("EXTRACTION_ALLOWED_PORTS: %w", err)
	}
	c.AllowedPorts = ports
	allow, err := netguard.ParsePrefixes(envcfg.CSV("EGRESS_ALLOW_CIDRS", ""))
	if err != nil {
		return c, fmt.Errorf("EGRESS_ALLOW_CIDRS: %w", err)
	}
	c.AllowPrefixes = allow
	switch {
	case c.ConnectTimeout <= 0 || c.RequestTimeout <= 0 || c.TunnelLifetime <= 0 || c.TunnelIdle <= 0:
		return c, fmt.Errorf("timeouts must be positive")
	case c.MaxBytes <= 0 || c.MaxConns <= 0:
		return c, fmt.Errorf("EGRESS_MAX_BYTES and EGRESS_MAX_CONNS must be positive")
	case c.DomainRPS <= 0 || c.DomainBurst <= 0:
		return c, fmt.Errorf("EGRESS_DOMAIN_RPS and EGRESS_DOMAIN_BURST must be positive")
	case c.DomainConcurrency < 0 || c.DomainConcurrency > 100:
		return c, fmt.Errorf("EGRESS_DOMAIN_CONCURRENCY must be 0..100 (0 = unlimited)")
	case c.DomainWait < 0 || c.DomainWait > time.Minute:
		return c, fmt.Errorf("EGRESS_DOMAIN_WAIT_MS must be 0..60000")
	}
	return c, nil
}

// Policy builds the destination policy.
func (c Config) Policy() netguard.Policy {
	return netguard.Policy{AllowedPorts: c.AllowedPorts, AllowPrefixes: c.AllowPrefixes}
}
