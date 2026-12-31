package config

import (
	"fmt"
	"net/netip"
	"time"

	"github.com/LumeshC/streamscale/pkg/envcfg"
	"github.com/LumeshC/streamscale/pkg/netguard"
	"github.com/LumeshC/streamscale/pkg/visit"
)

type Config struct {
	ListenAddr string
	HealthAddr string
	Brokers    []string
	Topic      string
	CountryDB  string // MMDB file; empty or missing: countries are unknown
	// CountryURL: the collector downloads the file itself every month; {month} stands for 2026-12. Empty: it does not.
	CountryURL string

	// TrustedProxies may say in X-Forwarded-For who the visitor is. Nobody else is believed.
	TrustedProxies []netip.Prefix

	AddressRPS, AddressBurst int
	SiteRPS, SiteBurst       int
	SpikeVisits              int // per hour, network and website; 0: spikes are not reported
	MaxConns                 int
	QueueSize                int
	MaxWait                  time.Duration // how long a visit waits for Kafka before it is lost
	// Drain: how long to go on answering after the signal to stop, until proxies have moved to another copy.
	Drain time.Duration
}

func Load() (Config, error) {
	c := Config{
		ListenAddr:   envcfg.String("COLLECTOR_LISTEN_ADDR", ":8084"),
		HealthAddr:   envcfg.String("COLLECTOR_HEALTH_ADDR", ":8085"),
		Brokers:      envcfg.CSV("KAFKA_BROKERS", "localhost:9092"),
		Topic:        envcfg.String("COLLECTOR_TOPIC", visit.Topic),
		CountryDB:    envcfg.String("COLLECTOR_COUNTRY_DB", ""),
		CountryURL:   envcfg.String("COLLECTOR_COUNTRY_DB_URL", ""),
		AddressRPS:   envcfg.Int("COLLECTOR_ADDRESS_RPS", 10),
		AddressBurst: envcfg.Int("COLLECTOR_ADDRESS_BURST", 60),
		SiteRPS:      envcfg.Int("COLLECTOR_SITE_RPS", 200),
		SiteBurst:    envcfg.Int("COLLECTOR_SITE_BURST", 1000),
		SpikeVisits:  envcfg.Int("COLLECTOR_SPIKE_VISITS", 300),
		MaxConns:     envcfg.Int("COLLECTOR_MAX_CONNS", 4096),
		QueueSize:    envcfg.Int("COLLECTOR_QUEUE", 20000),
		MaxWait:      time.Duration(envcfg.Int("COLLECTOR_MAX_WAIT_S", 60)) * time.Second,
	}
	c.Drain = time.Duration(envcfg.Int("COLLECTOR_DRAIN_S", 0)) * time.Second
	proxies, err := netguard.ParsePrefixes(envcfg.CSV("COLLECTOR_TRUSTED_PROXIES", ""))
	if err != nil {
		return c, fmt.Errorf("COLLECTOR_TRUSTED_PROXIES: %w", err)
	}
	c.TrustedProxies = proxies
	switch {
	case c.CountryURL != "" && c.CountryDB == "":
		return c, fmt.Errorf("COLLECTOR_COUNTRY_DB_URL needs COLLECTOR_COUNTRY_DB, the file to write")
	case len(c.Brokers) == 0 || c.Topic == "":
		return c, fmt.Errorf("KAFKA_BROKERS and COLLECTOR_TOPIC must be set")
	case c.AddressRPS < 1 || c.AddressBurst < 1 || c.SiteRPS < 1 || c.SiteBurst < 1:
		return c, fmt.Errorf("COLLECTOR_*_RPS and COLLECTOR_*_BURST must be positive")
	case c.SpikeVisits < 0:
		return c, fmt.Errorf("COLLECTOR_SPIKE_VISITS must not be negative")
	case c.MaxConns < 1 || c.QueueSize < 1:
		return c, fmt.Errorf("COLLECTOR_MAX_CONNS and COLLECTOR_QUEUE must be positive")
	case c.MaxWait < time.Second || c.MaxWait > 10*time.Minute:
		return c, fmt.Errorf("COLLECTOR_MAX_WAIT_S must be 1..600")
	case c.Drain < 0 || c.Drain > time.Minute:
		return c, fmt.Errorf("COLLECTOR_DRAIN_S must be 0..60")
	}
	return c, nil
}
