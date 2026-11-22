package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"syscall"
	"time"

	"github.com/LumeshC/streamscale/pkg/netguard"
)

// ErrBlocked means the destination IP or port is not allowed.
var ErrBlocked = errors.New("blocked destination")

// LookupFunc resolves a hostname. Injectable so tests can simulate DNS
// answers (including rebinding) without a DNS server.
type LookupFunc func(ctx context.Context, host string) ([]netip.Addr, error)

// SystemLookup uses the OS resolver.
func SystemLookup(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// Dialer resolves once, rejects the host if ANY answer is blocked, then dials
// the validated IP literal. The Control hook re-checks the IP actually being
// connected (defense in depth): the check happens on the address the kernel
// connects to, so DNS rebinding between check and connect is impossible.
type Dialer struct {
	Policy  netguard.Policy
	Lookup  LookupFunc
	Timeout time.Duration
}

// DialResult reports what was dialed (for logs).
type DialResult struct {
	IP netip.Addr
}

func (d *Dialer) control(_, address string, _ syscall.RawConn) error {
	host, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return ErrBlocked
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return ErrBlocked
	}
	port, _ := strconv.Atoi(portStr)
	if !d.Policy.AddrAllowed(ip) || !d.Policy.PortAllowed(port) {
		return ErrBlocked
	}
	return nil
}

// Dial connects to host:port subject to policy.
func (d *Dialer) Dial(ctx context.Context, host string, port int) (net.Conn, DialResult, error) {
	var res DialResult
	if !d.Policy.PortAllowed(port) {
		return nil, res, fmt.Errorf("%w: port %d", ErrBlocked, port)
	}
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		if _, err := d.Policy.CheckHost(host); err != nil {
			return nil, res, fmt.Errorf("%w: %s", ErrBlocked, netguard.ReasonOf(err))
		}
		lookup := d.Lookup
		if lookup == nil {
			lookup = SystemLookup
		}
		addrs, err = lookup(ctx, host)
		if err != nil {
			return nil, res, fmt.Errorf("resolve: %w", err)
		}
		if len(addrs) == 0 {
			return nil, res, errors.New("resolve: no addresses")
		}
	}
	for _, a := range addrs {
		if !d.Policy.AddrAllowed(a) {
			res.IP = a.Unmap()
			return nil, res, fmt.Errorf("%w: resolved address not allowed", ErrBlocked)
		}
	}
	nd := net.Dialer{Timeout: d.Timeout, Control: d.control}
	var last error
	for _, a := range addrs {
		res.IP = a.Unmap()
		conn, err := nd.DialContext(ctx, "tcp", net.JoinHostPort(res.IP.String(), strconv.Itoa(port)))
		if err == nil {
			return conn, res, nil
		}
		if errors.Is(err, ErrBlocked) {
			return nil, res, err
		}
		last = err
	}
	return nil, res, last
}
