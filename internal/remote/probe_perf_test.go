//go:build linux

package remote

import (
	"context"
	"fmt"
	"net"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// blackholePort returns a 127.0.0.1 port that drops SYNs like a firewalled
// host: a listener with backlog 0 that never accepts, its accept queue
// filled first. Linux drops a SYN to a listener whose accept queue is
// full, so dials to it time out instead of being refused.
func blackholePort(t *testing.T) int {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	port := sa.(*syscall.SockaddrInet4).Port
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for i := 0; ; i++ {
		c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err != nil {
			break // the queue is full: SYNs are dropped now
		}
		t.Cleanup(func() { c.Close() })
		if i > 16 {
			t.Skip("the kernel does not drop SYNs to a full accept queue")
		}
	}
	return port
}

// TestProbePerf measures one probe round (remote.Probe with the daemon's
// settings: 16 dials in flight, 3 s timeout) over 200 hosts of which half
// are unreachable, refused or dropping SYNs. It only reports; run it with
// ADHOC_PERF=1 go test -run TestProbePerf -v ./internal/remote/.
func TestProbePerf(t *testing.T) {
	if os.Getenv("ADHOC_PERF") == "" {
		t.Skip("set ADHOC_PERF=1 to measure the probe round")
	}
	// The closed port last: a later bind to port 0 could reuse it.
	hole, okPort := blackholePort(t), listenLocal(t)
	refused := closedPort(t)
	if refused == hole || refused == okPort {
		t.Skip("port reused; run again")
	}
	for _, mix := range []struct {
		name                  string
		ok, refused, timedOut int
	}{
		{"100 up + 100 refused", 100, 100, 0},
		{"100 up + 50 refused + 50 dropped", 100, 50, 50},
		{"100 up + 100 dropped", 100, 0, 100},
	} {
		var hosts []Host
		add := func(n, port int, kind string) {
			for i := range n {
				hosts = append(hosts, Host{Name: fmt.Sprintf("%s%03d", kind, i), Address: "127.0.0.1", Port: port})
			}
		}
		// Unreachable hosts first: the worst order for the reachable ones.
		add(mix.timedOut, hole, "drop")
		add(mix.refused, refused, "refused")
		add(mix.ok, okPort, "up")

		runtime.GC()
		var ru0, ru1 syscall.Rusage
		var ms0, ms1 runtime.MemStats
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru0)
		runtime.ReadMemStats(&ms0)
		start := time.Now()
		var lastUp time.Duration // when the last reachable host was reported
		res := ProbeEach(context.Background(), hosts, DefaultProbeConcurrency, DefaultProbeTimeout, func(_ string, r Reach) {
			if r.OK {
				lastUp = time.Since(start)
			}
		})
		wall := time.Since(start)
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru1)
		runtime.ReadMemStats(&ms1)

		counts := map[string]int{}
		for _, r := range res {
			if r.OK {
				counts["ok"]++
			} else {
				counts[r.Err]++
			}
		}
		if counts["ok"] != mix.ok || counts[ReachRefused] != mix.refused || counts[ReachTimeout] != mix.timedOut {
			t.Errorf("%s: results %v", mix.name, counts)
		}
		cpu := time.Duration(syscall.TimevalToNsec(ru1.Utime)-syscall.TimevalToNsec(ru0.Utime)) +
			time.Duration(syscall.TimevalToNsec(ru1.Stime)-syscall.TimevalToNsec(ru0.Stime))
		t.Logf("%-34s round %-8v all up known %-8v cpu %-6v allocs %5d (%3d KiB) results %v",
			mix.name, wall.Round(time.Millisecond), lastUp.Round(time.Millisecond), cpu.Round(time.Millisecond),
			ms1.Mallocs-ms0.Mallocs, (ms1.TotalAlloc-ms0.TotalAlloc)/1024, counts)
	}
}
