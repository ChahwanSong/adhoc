package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/orchestrate"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// ctxDaemon answers hook.ingest and session.context like the daemon: the
// context is reply (after delay), and every call is recorded.
type ctxDaemon struct {
	reply string
	delay time.Duration

	mu     sync.Mutex
	events []Event
	asks   []rpc.ContextParams
}

func (d *ctxDaemon) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case rpc.MethodHookIngest:
		var ev Event
		if err := json.Unmarshal(params, &ev); err != nil {
			return nil, err
		}
		d.mu.Lock()
		d.events = append(d.events, ev)
		d.mu.Unlock()
		return nil, nil
	case rpc.MethodSessionContext:
		var p rpc.ContextParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		d.mu.Lock()
		d.asks = append(d.asks, p)
		d.mu.Unlock()
		if d.delay > 0 {
			select {
			case <-time.After(d.delay):
			case <-ctx.Done():
			}
		}
		return rpc.ContextResult{Context: d.reply}, nil
	}
	return nil, fmt.Errorf("unknown method %q", method)
}

func (d *ctxDaemon) Subscribe() (<-chan rpc.Snapshot, func()) {
	return make(chan rpc.Snapshot), func() {}
}

func (d *ctxDaemon) calls() ([]Event, []rpc.ContextParams) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.events), slices.Clone(d.asks)
}

// serveCtx runs d on sock until the test ends and waits until it answers.
func serveCtx(t testing.TB, sock string, d *ctxDaemon) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = rpc.Serve(ctx, sock, d) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if c, err := rpc.Dial(sock, 100*time.Millisecond); err == nil {
			c.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("fake daemon did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

const promptPayload = `{"session_id":"cs-1","transcript_path":"/t.jsonl","cwd":"/w","hook_event_name":"UserPromptSubmit","prompt":"이 기능 검토하고 구현해"}`

// decodeOutput parses a hook's stdout as exactly one hook JSON object.
func decodeOutput(t *testing.T, out []byte) hookOutput {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	var o hookOutput
	if err := dec.Decode(&o); err != nil {
		t.Fatalf("stdout %q is not hook JSON: %v", out, err)
	}
	if rest := bytes.TrimSpace(out[dec.InputOffset():]); len(rest) != 0 {
		t.Fatalf("stdout has more than one JSON object: %q", out)
	}
	return o
}

// TestHookContextInjected: an answer from session.context is printed as
// the documented hook JSON output, for UserPromptSubmit and SessionStart,
// and the event is still delivered.
func TestHookContextInjected(t *testing.T) {
	getenv, p := testEnv(t, map[string]string{EnvSID: "sid-o", EnvPane: "%4"})
	proto := orchestrate.Protocol(6, "")
	d := &ctxDaemon{reply: proto}
	serveCtx(t, p.CtlSocket, d)

	var out bytes.Buffer
	if code := Run([]string{UserPromptSubmit}, strings.NewReader(promptPayload), &out, getenv); code != 0 {
		t.Fatalf("Run = %d", code)
	}
	o := decodeOutput(t, out.Bytes())
	if o.HookSpecificOutput.HookEventName != UserPromptSubmit || o.HookSpecificOutput.AdditionalContext != proto {
		t.Errorf("output = %+v", o)
	}
	if !strings.HasPrefix(out.String(), `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"`) ||
		!strings.HasSuffix(out.String(), "\"}}\n") {
		t.Errorf("raw output = %q", out.String())
	}
	evs, asks := d.calls()
	if len(evs) != 1 || evs[0].Event != UserPromptSubmit {
		t.Errorf("ingested %+v", evs)
	}
	want := rpc.ContextParams{SID: "sid-o", Pane: "%4", ClaudePID: os.Getppid(), Event: UserPromptSubmit,
		PromptHead: "이 기능 검토하고 구현해", SessionID: "cs-1"}
	if len(asks) != 1 || asks[0] != want {
		t.Errorf("session.context params = %+v, want %+v", asks, want)
	}

	out.Reset()
	start := `{"session_id":"cs-1","hook_event_name":"SessionStart","source":"startup"}`
	Run([]string{SessionStart}, strings.NewReader(start), &out, getenv)
	o = decodeOutput(t, out.Bytes())
	if o.HookSpecificOutput.HookEventName != SessionStart || o.HookSpecificOutput.AdditionalContext != proto {
		t.Errorf("SessionStart output = %+v", o)
	}
	if _, asks = d.calls(); len(asks) != 2 || asks[1].Source != SourceStartup {
		t.Errorf("SessionStart asked %+v", asks)
	}
	if evs, _ := ReadSpool(p.SpoolFile); len(evs) != 0 {
		t.Errorf("spooled %d events with a live daemon", len(evs))
	}
}

// TestHookContextSkipsAutomaticTurns: a <task-notification> turn never
// asks for context (it would repeat the protocol after every background
// agent) and prints nothing; async events never ask either.
func TestHookContextSkipsAutomaticTurns(t *testing.T) {
	getenv, p := testEnv(t, map[string]string{EnvSID: "sid-a"})
	d := &ctxDaemon{reply: "PROTOCOL"}
	serveCtx(t, p.CtlSocket, d)
	auto := `{"session_id":"cs-1","hook_event_name":"UserPromptSubmit","prompt":"<task-notification>\n<task-id>a1</task-id>\n<status>completed</status>"}`
	var out bytes.Buffer
	Run([]string{UserPromptSubmit}, strings.NewReader(auto), &out, getenv)
	Run([]string{Stop}, strings.NewReader(stopPayload), &out, getenv)
	Run([]string{PreToolUse}, strings.NewReader(`{"tool_name":"Agent"}`), &out, getenv)
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", out.String())
	}
	evs, asks := d.calls()
	if len(asks) != 0 {
		t.Errorf("session.context asked for %+v", asks)
	}
	if len(evs) != 3 || !evs[0].IsAutomaticTurn() {
		t.Errorf("ingested %+v", evs)
	}
}

// TestHookContextOffPrintsNothing: an empty answer (orchestrate off, an
// unknown session) and an error answer (an older daemon) print nothing.
func TestHookContextOffPrintsNothing(t *testing.T) {
	getenv, p := testEnv(t, map[string]string{EnvSID: "sid-off"})
	d := &ctxDaemon{}
	serveCtx(t, p.CtlSocket, d)
	var out bytes.Buffer
	Run([]string{UserPromptSubmit}, strings.NewReader(promptPayload), &out, getenv)
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", out.String())
	}
	if evs, asks := d.calls(); len(evs) != 1 || len(asks) != 1 {
		t.Errorf("calls = %d ingests, %d asks", len(evs), len(asks))
	}

	// A v0.4 daemon answers "unknown method" to session.context.
	getenv, p = testEnv(t, map[string]string{EnvSID: "sid-old"})
	old := &fakeDaemon{}
	serve(t, p.CtlSocket, old)
	Run([]string{UserPromptSubmit}, strings.NewReader(promptPayload), &out, getenv)
	if out.Len() != 0 {
		t.Errorf("stdout with an older daemon = %q", out.String())
	}
	if len(old.events()) != 1 {
		t.Errorf("older daemon got %d events", len(old.events()))
	}
}

// TestHookContextTimeout (review focus 2): a daemon that is slow to answer
// session.context, or does not answer at all, delays the prompt by at most
// rpc.ContextTimeout; nothing is printed and a lost event is spooled.
func TestHookContextTimeout(t *testing.T) {
	const budget = 250 * time.Millisecond
	getenv, p := testEnv(t, map[string]string{EnvSID: "sid-slow"})
	d := &ctxDaemon{reply: "PROTOCOL", delay: time.Second}
	serveCtx(t, p.CtlSocket, d)
	var out bytes.Buffer
	start := time.Now()
	Run([]string{UserPromptSubmit}, strings.NewReader(promptPayload), &out, getenv)
	if el := time.Since(start); el > budget {
		t.Errorf("Run took %v with a slow session.context, want <= %v", el, budget)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", out.String())
	}
	if evs, _ := d.calls(); len(evs) != 1 {
		t.Errorf("ingested %d events, want 1", len(evs))
	}
	if evs, _ := ReadSpool(p.SpoolFile); len(evs) != 0 {
		t.Errorf("spooled %d events although hook.ingest answered", len(evs))
	}

	// A daemon that accepts and never answers anything.
	getenv, p = testEnv(t, nil)
	if err := os.MkdirAll(filepath.Dir(p.CtlSocket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", p.CtlSocket)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	})
	out.Reset()
	start = time.Now()
	Run([]string{UserPromptSubmit}, strings.NewReader(promptPayload), &out, getenv)
	if el := time.Since(start); el > budget {
		t.Errorf("Run took %v against a hung daemon, want <= %v", el, budget)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q against a hung daemon", out.String())
	}
	if evs, _ := ReadSpool(p.SpoolFile); len(evs) != 1 || evs[0].Event != UserPromptSubmit {
		t.Errorf("spool = %+v, want the UserPromptSubmit", evs)
	}

	// No daemon at all: nothing printed, spooled, well within the budget.
	getenv, p = testEnv(t, nil)
	out.Reset()
	start = time.Now()
	Run([]string{SessionStart}, strings.NewReader(`{"session_id":"cs","source":"startup"}`), &out, getenv)
	if el := time.Since(start); el > budget || out.Len() != 0 {
		t.Errorf("no daemon: Run took %v, stdout %q", el, out.String())
	}
	if evs, _ := ReadSpool(p.SpoolFile); len(evs) != 1 {
		t.Errorf("no daemon: spooled %d events", len(evs))
	}
}

// TestHookContextLatency: `adhoc hook UserPromptSubmit` (the real binary)
// with a daemon that answers the full protocol stays under the sync-hook
// budget, p95 < 20 ms, and always prints the hook JSON.
func TestHookContextLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the adhoc binary")
	}
	if la := loadAvg(); la > 4.0 {
		t.Skipf("machine too loaded for a latency test (loadavg %.2f > 4.0)", la)
	}
	bin := buildAdhoc(t, t.TempDir())
	env, p := hookProcessEnv(t)
	proto := orchestrate.Protocol(6, "")
	d := &ctxDaemon{reply: proto}
	serveCtx(t, p.CtlSocket, d)

	run := func() (time.Duration, error) {
		cmd := exec.Command(bin, "hook", UserPromptSubmit)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(promptPayload)
		var out bytes.Buffer
		cmd.Stdout = &out
		start := time.Now()
		err := cmd.Run()
		el := time.Since(start)
		if err == nil {
			var o hookOutput
			if jerr := json.Unmarshal(out.Bytes(), &o); jerr != nil || o.HookSpecificOutput.AdditionalContext != proto {
				err = fmt.Errorf("stdout %q: %v", out.String(), jerr)
			}
		}
		return el, err
	}
	if _, err := run(); err != nil { // warm the page cache
		t.Fatal(err)
	}
	const runs = 50
	times := make([]time.Duration, 0, runs)
	for range runs {
		el, err := run()
		if err != nil {
			t.Fatal(err)
		}
		times = append(times, el)
	}
	slices.Sort(times)
	p95 := times[(runs*95+99)/100-1]
	t.Logf("adhoc hook UserPromptSubmit with context: min %v  p50 %v  p95 %v  max %v", times[0], times[runs/2], p95, times[runs-1])
	if p95 >= 20*time.Millisecond {
		if la := loadAvg(); la > 4.0 {
			t.Skipf("p95 %v but machine became loaded (loadavg %.2f)", p95, la)
		}
		t.Errorf("p95 wall time %v, want < 20ms", p95)
	}
	if evs, asks := d.calls(); len(evs) != runs+1 || len(asks) != runs+1 {
		t.Errorf("daemon got %d ingests and %d asks, want %d each", len(evs), len(asks), runs+1)
	}
}
