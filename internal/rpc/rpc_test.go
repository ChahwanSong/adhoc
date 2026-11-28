package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/testutil"
)

const waitTimeout = 5 * time.Second

// testHandler echoes params, fails on demand and broadcasts snapshots.
type testHandler struct {
	mu      sync.Mutex
	cur     Snapshot
	subs    map[chan Snapshot]struct{}
	blocked atomic.Int64 // publishes that could not hand a snapshot over promptly

	onShutdown func()
}

func newTestHandler() *testHandler {
	return &testHandler{subs: map[chan Snapshot]struct{}{}}
}

func (h *testHandler) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "echo":
		return params, nil
	case "fail":
		return nil, errors.New("boom")
	case "panic":
		panic("kaboom")
	case "nil":
		return nil, nil
	case MethodPing:
		return PingResult{Version: "test", PID: os.Getpid()}, nil
	case MethodDaemonShutdown:
		if h.onShutdown != nil {
			h.onShutdown()
		}
		return "bye", nil
	}
	return nil, fmt.Errorf("unknown method %q", method)
}

func (h *testHandler) Subscribe() (<-chan Snapshot, func()) {
	ch := make(chan Snapshot, 1)
	h.mu.Lock()
	ch <- h.cur
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *testHandler) subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// publish hands s to every subscriber with a blocking send, so it only
// completes promptly if Serve drains subscription channels on its own.
func (h *testHandler) publish(s Snapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cur = s
	for ch := range h.subs {
		select {
		case ch <- s:
		case <-time.After(2 * time.Second):
			h.blocked.Add(1)
		}
	}
}

func sockPath(t *testing.T) string {
	return filepath.Join(testutil.ShortTempDir(t), "run", "ctl.sock")
}

func TestSocketPathTooLong(t *testing.T) {
	long := "/" + strings.Repeat("d", MaxSocketPath) + "/ctl.sock"
	if err := Serve(context.Background(), long, nil); err == nil || !strings.Contains(err.Error(), "unix socket limit") {
		t.Errorf("Serve on a too-long path: %v", err)
	}
	if _, err := Dial(long, time.Second); err == nil || !strings.Contains(err.Error(), "unix socket limit") {
		t.Errorf("Dial on a too-long path: %v", err)
	}
	if err := CheckSocketPath("/" + strings.Repeat("d", MaxSocketPath-1)); err != nil {
		t.Errorf("path at the limit rejected: %v", err)
	}
}

// startServer runs Serve on a fresh socket and returns the path and a stop
// func; stop (also run at cleanup) waits for Serve to return nil.
func startServer(t *testing.T, h Handler) (string, func()) {
	t.Helper()
	return startServerAt(t, sockPath(t), h)
}

func startServerAt(t *testing.T, path string, h Handler) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- Serve(ctx, path, h) }()
	waitDialable(t, path, errc)
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-errc:
				if err != nil {
					t.Errorf("Serve returned %v", err)
				}
			case <-time.After(waitTimeout):
				t.Error("Serve did not return after cancel")
			}
		})
	}
	t.Cleanup(stop)
	return path, stop
}

func waitDialable(t *testing.T, path string, errc chan error) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for time.Now().Before(deadline) {
		select {
		case err := <-errc:
			t.Fatalf("Serve exited early: %v", err)
		default:
		}
		if nc, err := net.DialTimeout("unix", path, 100*time.Millisecond); err == nil {
			nc.Close()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("socket %s never became dialable", path)
}

func dial(t *testing.T, path string) *Client {
	t.Helper()
	c, err := Dial(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func testCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	t.Cleanup(cancel)
	return ctx
}

func recvSnapshot(t *testing.T, ch <-chan Snapshot) Snapshot {
	t.Helper()
	select {
	case s, ok := <-ch:
		if !ok {
			t.Fatal("snapshot channel closed")
		}
		return s
	case <-time.After(waitTimeout):
		t.Fatal("timed out waiting for snapshot")
	}
	return Snapshot{}
}

// waitSeq reads until a snapshot with Seq >= seq arrives and returns it.
func waitSeq(t *testing.T, ch <-chan Snapshot, seq uint64) Snapshot {
	t.Helper()
	for {
		if s := recvSnapshot(t, ch); s.Seq >= seq {
			return s
		}
	}
}

func waitClosed(t *testing.T, ch <-chan Snapshot) {
	t.Helper()
	deadline := time.After(waitTimeout)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("snapshot channel not closed")
		}
	}
}

func TestCallRoundTrip(t *testing.T) {
	path, _ := startServer(t, newTestHandler())
	c := dial(t, path)
	ctx := testCtx(t)

	if c.Path() != path {
		t.Errorf("Path() = %q, want %q", c.Path(), path)
	}

	in := NewParams{Name: "a b", Cwd: "/tmp/x", Profile: "orchestrator", Trust: true}
	var out NewParams
	if err := c.Call(ctx, "echo", in, &out); err != nil {
		t.Fatal(err)
	}
	if out != in {
		t.Errorf("echo = %+v, want %+v", out, in)
	}

	var ping PingResult
	if err := c.Call(ctx, MethodPing, nil, &ping); err != nil {
		t.Fatal(err)
	}
	if ping.Version != "test" || ping.PID != os.Getpid() {
		t.Errorf("ping = %+v", ping)
	}

	// nil params arrive as absent params; nil result is discarded.
	var raw json.RawMessage
	if err := c.Call(ctx, "echo", nil, &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 0 && string(raw) != "null" {
		t.Errorf("echo(nil) result = %s, want empty or null", raw)
	}
	if err := c.Call(ctx, MethodPing, nil, nil); err != nil {
		t.Fatal(err)
	}
	ping = PingResult{Version: "keep"}
	if err := c.Call(ctx, "nil", nil, &ping); err != nil || ping.Version != "keep" {
		t.Errorf("nil result: err=%v ping=%+v", err, ping)
	}
}

func TestCallError(t *testing.T) {
	path, _ := startServer(t, newTestHandler())
	c := dial(t, path)
	ctx := testCtx(t)

	err := c.Call(ctx, "fail", nil, nil)
	if err == nil || err.Error() != "boom" {
		t.Fatalf("fail: err = %v, want boom", err)
	}
	if err := c.Call(ctx, "nope", nil, nil); err == nil || !strings.Contains(err.Error(), "unknown method") {
		t.Fatalf("unknown method: err = %v", err)
	}
	if err := c.Call(ctx, "panic", nil, nil); err == nil || !strings.Contains(err.Error(), "kaboom") {
		t.Fatalf("panic: err = %v", err)
	}
	var bad int
	if err := c.Call(ctx, "echo", "text", &bad); err == nil {
		t.Fatal("decoding a string into int should fail")
	}
	// The connection survives errors.
	if err := c.Call(ctx, MethodPing, nil, nil); err != nil {
		t.Fatalf("ping after errors: %v", err)
	}
}

func TestMalformedRequestKeepsConnection(t *testing.T) {
	path, _ := startServer(t, newTestHandler())
	nc, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	nc.SetDeadline(time.Now().Add(waitTimeout))
	fmt.Fprintf(nc, "not json\n\n{\"id\":7,\"method\":\"daemon.ping\"}\n")
	r := bufio.NewScanner(nc)
	var got []Response
	for len(got) < 2 && r.Scan() {
		var resp Response
		if err := json.Unmarshal(r.Bytes(), &resp); err != nil {
			t.Fatalf("bad line %q: %v", r.Bytes(), err)
		}
		got = append(got, resp)
	}
	if len(got) != 2 {
		t.Fatalf("got %d responses: %v", len(got), r.Err())
	}
	if got[0].ID != 0 || got[0].Error == "" {
		t.Errorf("malformed request response = %+v", got[0])
	}
	if got[1].ID != 7 || got[1].Error != "" || len(got[1].Result) == 0 {
		t.Errorf("ping response = %+v", got[1])
	}
}

func TestSubscribeReceivesSnapshots(t *testing.T) {
	h := newTestHandler()
	h.cur = Snapshot{Version: "v", Seq: 1, Focus: FocusSidebar}
	path, _ := startServer(t, h)
	c := dial(t, path)
	ctx := testCtx(t)

	ch, err := c.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s := recvSnapshot(t, ch); s.Seq != 1 || s.Version != "v" || s.Focus != FocusSidebar {
		t.Fatalf("first snapshot = %+v", s)
	}

	since := time.Date(2026, 11, 29, 1, 2, 3, 0, time.UTC)
	h.publish(Snapshot{Seq: 2, Shown: "abc", Sessions: []SessionView{{ID: "abc", Short: "abc", Index: 1, Since: since}}, Counts: map[string]int{"idle": 1}})
	s := recvSnapshot(t, ch)
	if s.Seq != 2 || s.Shown != "abc" || len(s.Sessions) != 1 || !s.Sessions[0].Since.Equal(since) || s.Counts["idle"] != 1 {
		t.Fatalf("second snapshot = %+v", s)
	}

	// Calls keep working on the subscribed connection.
	if err := c.Call(ctx, MethodPing, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Subscribe(ctx); err == nil {
		t.Fatal("second Subscribe on one Client should fail")
	}
}

func TestSubscribeTwiceOnConnectionFails(t *testing.T) {
	path, _ := startServer(t, newTestHandler())
	c := dial(t, path)
	ctx := testCtx(t)
	if err := c.Call(ctx, MethodStateSubscribe, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(ctx, MethodStateSubscribe, nil, nil); err == nil {
		t.Fatal("second state.subscribe on one connection should fail")
	}
}

func TestSubscribeCtxCancelClosesChannel(t *testing.T) {
	path, _ := startServer(t, newTestHandler())
	c := dial(t, path)
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := c.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	recvSnapshot(t, ch)
	cancel()
	waitClosed(t, ch)
	if err := c.Call(testCtx(t), MethodPing, nil, nil); err != nil {
		t.Fatalf("Call after subscription ctx cancel: %v", err)
	}
}

func TestClientCloseEndsSubscriptionAndReleasesHandler(t *testing.T) {
	h := newTestHandler()
	path, _ := startServer(t, h)
	c := dial(t, path)
	ch, err := c.Subscribe(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	recvSnapshot(t, ch)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, ch)
	if err := c.Call(testCtx(t), MethodPing, nil, nil); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Call after Close: err = %v, want net.ErrClosed", err)
	}
	deadline := time.Now().Add(waitTimeout)
	for h.subscribers() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("server did not cancel the subscription after the client left")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A subscriber that never reads must not block the handler or other clients,
// and a reader that falls behind still ends up with the latest snapshot.
func TestSlowSubscriberDoesNotBlock(t *testing.T) {
	h := newTestHandler()
	path, _ := startServer(t, h)
	ctx := testCtx(t)

	stuck, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer stuck.Close()
	fmt.Fprintf(stuck, "{\"id\":1,\"method\":%q}\n", MethodStateSubscribe)

	lagging := dial(t, path)
	lagCh, err := lagging.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(waitTimeout)
	for h.subscribers() != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("subscribers = %d, want 2", h.subscribers())
		}
		time.Sleep(5 * time.Millisecond)
	}

	// ~32MB in total: far beyond the socket buffers of the stuck reader.
	big := strings.Repeat("x", 64<<10)
	const n = 500
	start := time.Now()
	for i := 1; i <= n; i++ {
		h.publish(Snapshot{Seq: uint64(i), Sessions: []SessionView{{ID: "s", Detail: big}}})
	}
	if b := h.blocked.Load(); b != 0 {
		t.Fatalf("%d publishes blocked on a subscription channel", b)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("publishing took %v", d)
	}

	other := dial(t, path)
	if err := other.Call(ctx, MethodPing, nil, nil); err != nil {
		t.Fatalf("ping while a subscriber is stuck: %v", err)
	}
	received := 0
	for {
		s := recvSnapshot(t, lagCh)
		received++
		if s.Seq == n {
			break
		}
	}
	if received > n+1 {
		t.Errorf("received %d snapshots for %d publishes", received, n)
	}
}

func TestStaleSocketReplaced(t *testing.T) {
	path := sockPath(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	if fi, err := os.Lstat(path); err != nil || fi.Mode().Type() != fs.ModeSocket {
		t.Fatalf("stale socket not left behind: %v", err)
	}

	startServerAt(t, path, newTestHandler())
	c := dial(t, path)
	if err := c.Call(testCtx(t), MethodPing, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestServeRefusesLiveSocket(t *testing.T) {
	path, _ := startServer(t, newTestHandler())
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	if err := Serve(ctx, path, newTestHandler()); err == nil || !strings.Contains(err.Error(), "another server") {
		t.Fatalf("second Serve: err = %v", err)
	}
	c := dial(t, path)
	if err := c.Call(testCtx(t), MethodPing, nil, nil); err != nil {
		t.Fatalf("first server broken by second Serve: %v", err)
	}
}

func TestServeRefusesNonSocket(t *testing.T) {
	path := filepath.Join(testutil.ShortTempDir(t), "ctl.sock")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Serve(testCtx(t), path, newTestHandler()); err == nil {
		t.Fatal("Serve over a regular file should fail")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "keep" {
		t.Fatalf("regular file was touched: %q %v", b, err)
	}
}

func TestSocketPermissions(t *testing.T) {
	path, _ := startServer(t, newTestHandler())
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Type() != fs.ModeSocket || fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %v, want socket 0600", fi.Mode())
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("socket dir mode = %v, want 0700", di.Mode().Perm())
	}
}

func TestConcurrentCalls(t *testing.T) {
	h := newTestHandler()
	path, _ := startServer(t, h)
	c := dial(t, path)
	ctx := testCtx(t)

	ch, err := c.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stopPub := make(chan struct{})
	pubDone := make(chan struct{})
	go func() {
		defer close(pubDone)
		for i := uint64(1); ; i++ {
			select {
			case <-stopPub:
				return
			default:
				h.publish(Snapshot{Seq: i})
			}
		}
	}()

	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for i := range 50 {
		wg.Go(func() {
			for j := range 20 {
				in := RenameParams{ID: fmt.Sprint(i), Name: fmt.Sprintf("n-%d-%d", i, j)}
				var out RenameParams
				if err := c.Call(ctx, "echo", in, &out); err != nil {
					errs <- err
					return
				}
				if out != in {
					errs <- fmt.Errorf("got %+v, want %+v", out, in)
					return
				}
			}
		})
	}
	wg.Wait()
	close(stopPub)
	<-pubDone
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	recvSnapshot(t, ch)
}

func TestServerStopClosesClients(t *testing.T) {
	path, stop := startServer(t, newTestHandler())
	c := dial(t, path)
	ch, err := c.Subscribe(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	recvSnapshot(t, ch)
	stop()
	waitClosed(t, ch)
	if err := c.Call(testCtx(t), MethodPing, nil, nil); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Call after server stop: err = %v, want net.ErrClosed", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("socket not removed after Serve returned: %v", err)
	}
	if _, err := Dial(path, 100*time.Millisecond); err == nil {
		t.Fatal("Dial succeeded after server stop")
	}
}

// daemon.shutdown cancels the server ctx from inside Handle; its response
// must still reach the caller.
func TestShutdownResponseDelivered(t *testing.T) {
	h := newTestHandler()
	path := sockPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.onShutdown = cancel
	errc := make(chan error, 1)
	go func() { errc <- Serve(ctx, path, h) }()
	waitDialable(t, path, errc)

	c := dial(t, path)
	var got string
	if err := c.Call(testCtx(t), MethodDaemonShutdown, nil, &got); err != nil {
		t.Fatal(err)
	}
	if got != "bye" {
		t.Errorf("shutdown result = %q", got)
	}
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(waitTimeout):
		t.Fatal("Serve did not return after shutdown")
	}
}

func TestCallCtxTimeout(t *testing.T) {
	// A server that accepts but never answers.
	path := filepath.Join(testutil.ShortTempDir(t), "mute.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		nc, err := ln.Accept()
		if err == nil {
			defer nc.Close()
			buf := make([]byte, 1024)
			for {
				if _, err := nc.Read(buf); err != nil {
					return
				}
			}
		}
	}()
	c := dial(t, path)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c.Call(ctx, MethodPing, nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
}

func TestPushWireFormat(t *testing.T) {
	b, err := json.Marshal(Push{Event: EventSnapshot, Snapshot: &Snapshot{Seq: 3}})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if string(m["event"]) != `"snapshot"` {
		t.Errorf("event = %s", m["event"])
	}
	b, _ = json.Marshal(Response{ID: 4})
	if string(b) != `{"id":4}` {
		t.Errorf("empty response = %s", b)
	}
}
