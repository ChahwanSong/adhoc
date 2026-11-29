package remote

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// listenLocal starts a TCP listener on 127.0.0.1 that accepts and closes
// connections until the test ends, and returns its port.
func listenLocal(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// closedPort returns a 127.0.0.1 port with nothing listening on it.
func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

// blackholeDial wraps the real dialer but never completes dials to
// "blackhole" addresses, like a firewalled host that drops SYNs.
func blackholeDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, _ := net.SplitHostPort(addr)
	if host == "blackhole.test" {
		<-ctx.Done()
		return nil, &net.OpError{Op: "dial", Net: network, Err: ctx.Err()}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

func TestProbeOKAndTimeout(t *testing.T) {
	okPort := listenLocal(t)
	hosts := []Host{
		{Name: "up", Address: "127.0.0.1", Port: okPort},
		{Name: "refused", Address: "127.0.0.1", Port: closedPort(t)},
		{Name: "dropped", Address: "blackhole.test", Port: 22},
		{Name: "jumped", Address: "10.0.0.1", Port: 22, Proxy: "bastion"},
	}
	start := time.Now()
	res := probe(context.Background(), hosts, 4, 200*time.Millisecond, blackholeDial, nil)
	elapsed := time.Since(start)

	if len(res) != len(hosts) {
		t.Fatalf("results = %v", res)
	}
	if r := res["up"]; !r.OK || r.Err != "" || r.Latency <= 0 || r.At.IsZero() {
		t.Errorf("up = %+v", r)
	}
	if r := res["refused"]; r.OK || r.Err != ReachRefused {
		t.Errorf("refused = %+v", r)
	}
	if r := res["dropped"]; r.OK || r.Err != ReachTimeout {
		t.Errorf("dropped = %+v, want timeout", r)
	}
	if r := res["jumped"]; r.OK || !r.Skipped || r.Err != ReachProxied {
		t.Errorf("jumped = %+v, want skipped", r)
	}
	if elapsed > 2*time.Second {
		t.Errorf("probe took %v; the timeout must bound it", elapsed)
	}
}

// TestProbeEachStreams: each sees a reachable host's result while a host
// that drops SYNs is still being dialed, and every result exactly once.
func TestProbeEachStreams(t *testing.T) {
	hosts := []Host{
		{Name: "dropped", Address: "blackhole.test", Port: 22},
		{Name: "up", Address: "127.0.0.1", Port: listenLocal(t)},
		{Name: "jumped", Address: "10.0.0.1", Port: 22, Proxy: "bastion"},
	}
	upSeen := make(chan struct{})
	var seen []string // written only from each, which is serialized
	each := func(name string, r Reach) {
		seen = append(seen, name)
		if name == "up" && r.OK {
			close(upSeen)
		}
	}
	done := make(chan map[string]Reach, 1)
	go func() { done <- probe(context.Background(), hosts, 4, 2*time.Second, blackholeDial, each) }()
	select {
	case <-upSeen:
	case <-done:
		t.Fatal("probe returned before reporting the reachable host")
	case <-time.After(time.Second):
		t.Fatal("reachable host not reported while the dropped one was pending")
	}
	res := <-done
	slices.Sort(seen)
	if want := []string{"dropped", "jumped", "up"}; !slices.Equal(seen, want) {
		t.Errorf("each saw %q, want %q", seen, want)
	}
	if res["dropped"].Err != ReachTimeout || !res["up"].OK || !res["jumped"].Skipped {
		t.Errorf("results %+v", res)
	}
}

// TestProbeSecondPass: every host is dialed for probeFirstPass first; only
// those that time out are dialed again, for the rest of the timeout, so a
// slow but reachable host still ends up OK and a silent one is reported
// down once its dials used up the timeout.
func TestProbeSecondPass(t *testing.T) {
	upPort := listenLocal(t)
	var mu sync.Mutex
	dials := map[string]int{}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		mu.Lock()
		dials[host]++
		mu.Unlock()
		if host == "slow.test" { // answers after 2× the first-pass bound
			select {
			case <-time.After(2 * probeFirstPass):
			case <-ctx.Done():
				return nil, &net.OpError{Op: "dial", Net: network, Err: ctx.Err()}
			}
			addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(upPort))
		}
		return blackholeDial(ctx, network, addr)
	}
	hosts := []Host{
		{Name: "dropped", Address: "blackhole.test", Port: 22},
		{Name: "slow", Address: "slow.test", Port: 22},
		{Name: "up", Address: "127.0.0.1", Port: upPort},
	}
	timeout := 4 * probeFirstPass
	start := time.Now()
	res := probe(context.Background(), hosts, 4, timeout, dial, nil)
	elapsed := time.Since(start)
	if !res["up"].OK || !res["slow"].OK || res["dropped"].Err != ReachTimeout {
		t.Errorf("results %+v", res)
	}
	if dials["127.0.0.1"] != 1 || dials["slow.test"] != 2 || dials["blackhole.test"] != 2 {
		t.Errorf("dials %v: want the reachable host once, the others twice", dials)
	}
	if lo, hi := timeout, timeout+2*time.Second; elapsed < lo || elapsed > hi {
		t.Errorf("round took %v, want %v..%v", elapsed, lo, hi)
	}
}

func TestProbeRealDialer(t *testing.T) {
	port := listenLocal(t)
	res := Probe(context.Background(), []Host{
		{Name: "a", Address: "127.0.0.1", Port: port},
		{Name: "b", Address: "[::1]", Port: closedPort(t)}, // bracketed IPv6; refused or unreachable
	}, 0, 0)
	if !res["a"].OK {
		t.Errorf("a = %+v", res["a"])
	}
	if res["b"].OK {
		t.Errorf("b = %+v, want failure", res["b"])
	}
}

func TestProbeConcurrencyBound(t *testing.T) {
	var inFlight, peak atomic.Int32
	var mu sync.Mutex
	seen := map[string]bool{}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		mu.Lock()
		seen[addr] = true
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		return nil, errors.New("boom")
	}
	var hosts []Host
	for i := range 40 {
		hosts = append(hosts, Host{Name: fmt.Sprintf("h%02d", i), Address: "10.0.0." + strconv.Itoa(i)})
	}
	res := probe(context.Background(), hosts, 4, time.Second, dial, nil)
	if p := peak.Load(); p > 4 || p < 1 {
		t.Errorf("peak in-flight dials = %d, want 1..4", p)
	}
	if len(res) != 40 || len(seen) != 40 {
		t.Errorf("results %d, dialed %d; want 40 each", len(res), len(seen))
	}
	if !seen["10.0.0.1:22"] {
		t.Errorf("port 22 not defaulted: %v", seen)
	}
	if r := res["h00"]; r.OK || r.Err != "boom" {
		t.Errorf("h00 = %+v", r)
	}
}

func TestProbeCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var started atomic.Int32
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if started.Add(1) == 2 {
			cancel()
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	hosts := make([]Host, 10)
	for i := range hosts {
		hosts[i] = Host{Name: fmt.Sprintf("h%d", i), Address: "x"}
	}
	done := make(chan map[string]Reach)
	go func() { done <- probe(ctx, hosts, 2, time.Minute, dial, nil) }()
	select {
	case res := <-done:
		if len(res) != len(hosts) {
			t.Fatalf("results = %d, want %d", len(res), len(hosts))
		}
		for name, r := range res {
			if r.OK || r.Err != ReachCanceled {
				t.Errorf("%s = %+v, want canceled", name, r)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Probe did not return after cancel")
	}
}

func TestClassifyDialErr(t *testing.T) {
	bg := context.Background()
	cases := []struct {
		err  error
		want string
	}{
		{&net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}, ReachDNS},
		{&net.DNSError{Err: "i/o timeout", Name: "x", IsTimeout: true}, ReachTimeout},
		{context.DeadlineExceeded, ReachTimeout},
		{errors.New("weird\x1b[31m failure"), "weird [31m failure"},
	}
	for _, c := range cases {
		if got := classifyDialErr(bg, c.err); got != c.want {
			t.Errorf("classify(%v) = %q, want %q", c.err, got, c.want)
		}
	}
	if got := truncateUTF8("가나다", 4); got != "가" {
		t.Errorf("truncateUTF8 = %q", got)
	}
}
