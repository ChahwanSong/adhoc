package remote

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Probe defaults (plan v0.7 Global Constraints): TCP connect only, never
// ICMP; the caller re-probes every DefaultProbeInterval.
const (
	DefaultProbeConcurrency = 16
	DefaultProbeTimeout     = 3 * time.Second
	DefaultProbeInterval    = 30 * time.Second
)

// Reach error classes stored in Reach.Err. Other failures carry a short,
// sanitized error message instead.
const (
	ReachTimeout     = "timeout"
	ReachDNS         = "dns"
	ReachRefused     = "refused"
	ReachUnreachable = "unreachable"
	ReachCanceled    = "canceled"
	ReachProxied     = "proxied"
)

// Reach is the outcome of probing one host.
type Reach struct {
	OK      bool          `json:"ok"`
	Latency time.Duration `json:"latency"` // TCP connect time (includes DNS)
	Err     string        `json:"err,omitempty"`
	At      time.Time     `json:"at"`
	// Skipped is set for hosts reached through ProxyJump/ProxyCommand:
	// their address is not expected to be reachable from here, so the
	// result is "unknown" rather than down (Err = ReachProxied).
	Skipped bool `json:"skipped,omitempty"`
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// probeFirstPass bounds the first dial to every host. A host that drops
// SYNs holds its dial slot for the whole timeout, so with one pass the
// reachable hosts queued behind many such hosts would wait for them (100
// of them at the defaults: about 19 s). A reachable host answers a SYN in
// well under this; the ones that time out are dialed again for the rest of
// the timeout before they are reported down.
const probeFirstPass = 500 * time.Millisecond

// Probe TCP-connects to every host's Address:Port (port 22 when unset)
// with at most concurrency dials in flight (DefaultProbeConcurrency when
// <= 0), each bounded by timeout (DefaultProbeTimeout when <= 0) including
// DNS resolution. When timeout exceeds probeFirstPass every host is first
// dialed for probeFirstPass and only those that time out are dialed again,
// for the rest of timeout, once all first dials are done. The result is
// keyed by Host.Name and holds an entry for every host. Cancelling ctx
// makes Probe return promptly, with ReachCanceled for hosts not yet probed.
func Probe(ctx context.Context, hosts []Host, concurrency int, timeout time.Duration) map[string]Reach {
	return ProbeEach(ctx, hosts, concurrency, timeout, nil)
}

// ProbeEach is Probe that also hands each host's final result to each
// (when not nil) as soon as it is known, one call at a time, all before
// ProbeEach returns, so a caller can show the reachable hosts while the
// silent ones are still timing out.
func ProbeEach(ctx context.Context, hosts []Host, concurrency int, timeout time.Duration, each func(name string, r Reach)) map[string]Reach {
	var d net.Dialer
	return probe(ctx, hosts, concurrency, timeout, d.DialContext, each)
}

func probe(ctx context.Context, hosts []Host, concurrency int, timeout time.Duration, dial dialFunc, each func(string, Reach)) map[string]Reach {
	if concurrency <= 0 {
		concurrency = DefaultProbeConcurrency
	}
	if timeout <= 0 {
		timeout = DefaultProbeTimeout
	}
	var (
		mu      sync.Mutex
		out     = make(map[string]Reach, len(hosts))
		retry   []Host // timed out in the first pass
		pending []Host
	)
	set := func(name string, r Reach) {
		mu.Lock()
		defer mu.Unlock()
		out[name] = r
		if each != nil {
			each(name, r)
		}
	}
	for _, h := range hosts {
		if h.Proxy != "" {
			set(h.Name, Reach{Err: ReachProxied, Skipped: true, At: time.Now()})
			continue
		}
		pending = append(pending, h)
	}
	final := func(h Host, r Reach) { set(h.Name, r) }
	if timeout <= probeFirstPass {
		probePass(ctx, pending, concurrency, timeout, dial, final)
		return out
	}
	probePass(ctx, pending, concurrency, probeFirstPass, dial, func(h Host, r Reach) {
		if r.Err != ReachTimeout {
			final(h, r)
			return
		}
		mu.Lock()
		retry = append(retry, h)
		mu.Unlock()
	})
	// Each host's dials together stay within timeout.
	probePass(ctx, retry, concurrency, timeout-probeFirstPass, dial, final)
	return out
}

// probePass dials hosts with at most concurrency dials in flight, each
// bounded by timeout, and hands every result to done (called from several
// goroutines). Hosts not dialed because ctx ended get ReachCanceled.
func probePass(ctx context.Context, hosts []Host, concurrency int, timeout time.Duration, dial dialFunc, done func(Host, Reach)) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, concurrency)
	for _, h := range hosts {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			done(h, Reach{Err: ReachCanceled, At: time.Now()})
			continue
		}
		wg.Add(1)
		go func(h Host) {
			defer func() { <-sem; wg.Done() }()
			done(h, probeOne(ctx, h, timeout, dial))
		}(h)
	}
	wg.Wait()
}

func probeOne(ctx context.Context, h Host, timeout time.Duration, dial dialFunc) Reach {
	addr := h.Address
	if addr == "" {
		addr = h.Name
	}
	port := h.Port
	if port <= 0 {
		port = DefaultSSHPort
	}
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	conn, err := dial(hctx, "tcp", net.JoinHostPort(trimBrackets(addr), strconv.Itoa(port)))
	r := Reach{Latency: time.Since(start), At: time.Now()}
	if err != nil {
		r.Err = classifyDialErr(ctx, err)
		return r
	}
	conn.Close()
	r.OK = true
	return r
}

// trimBrackets strips the brackets of an IPv6 literal written "[::1]";
// net.JoinHostPort adds its own.
func trimBrackets(a string) string {
	if len(a) > 2 && a[0] == '[' && a[len(a)-1] == ']' {
		return a[1 : len(a)-1]
	}
	return a
}

func classifyDialErr(parent context.Context, err error) string {
	if errors.Is(parent.Err(), context.Canceled) {
		return ReachCanceled
	}
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr) && !dnsErr.IsTimeout:
		return ReachDNS
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return ReachTimeout
	case errors.Is(err, syscall.ECONNREFUSED):
		return ReachRefused
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return ReachUnreachable
	}
	return truncateUTF8(sanitizeText(err.Error()), 120)
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
