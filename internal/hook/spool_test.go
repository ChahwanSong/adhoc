package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestSpoolRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "spool.jsonl") // parent created on demand
	if evs, err := ReadSpool(path); err != nil || evs != nil {
		t.Fatalf("ReadSpool(missing) = %v, %v", evs, err)
	}
	if err := TruncateSpool(path); err != nil {
		t.Fatalf("TruncateSpool(missing) = %v", err)
	}
	want := []Event{
		{Event: PreToolUse, TS: 3, SID: "a", ToolName: "Bash"},
		{Event: PostToolUse, TS: 1, SID: "a", ToolName: "Bash"},
		{Event: Stop, TS: 2, SID: "b", LastMessage: "안녕", BackgroundTasks: 1},
	}
	for _, ev := range want {
		if err := AppendSpool(path, ev); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadSpool(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("ReadSpool = %d events, want %d", len(got), len(want))
	}
	for i := range want { // file order, not TS order
		if got[i].Event != want[i].Event || got[i].TS != want[i].TS || got[i].LastMessage != want[i].LastMessage {
			t.Errorf("event %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if err := TruncateSpool(path); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadSpool(path); len(got) != 0 {
		t.Errorf("after truncate: %d events", len(got))
	}
	// Appends after a truncate start a fresh file.
	if err := AppendSpool(path, want[0]); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadSpool(path); len(got) != 1 {
		t.Errorf("after re-append: %d events", len(got))
	}
}

func TestSpoolSkipsMalformedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spool.jsonl")
	content := `{"event":"Stop","ts":1}` + "\n" +
		"not json\n" +
		"\n" +
		`{"ts":5}` + "\n" + // no event name
		`{"event":"PreToolUse","ts":2,"tool_name":"Read"}` + "\n" +
		`{"event":"Stop","ts":3,"last_mes` // torn last line
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSpool(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Event != Stop || got[1].ToolName != "Read" {
		t.Errorf("ReadSpool = %+v", got)
	}
}

func TestSpoolShrinksOversizedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spool.jsonl")
	big := strings.Repeat("한", MaxSpoolLine) // 3 bytes each: far over the limit
	raw, _ := json.Marshal(map[string]string{"x": strings.Repeat("y", MaxSpoolLine)})

	// Raw goes first: once it is dropped the line fits untouched.
	if err := AppendSpool(path, Event{Event: Stop, TS: 1, LastMessage: "keep", Raw: raw}); err != nil {
		t.Fatal(err)
	}
	// Then LastMessage is cut (on a rune boundary).
	if err := AppendSpool(path, Event{Event: Stop, TS: 2, LastMessage: big, PromptHead: "p", Raw: raw}); err != nil {
		t.Fatal(err)
	}
	// Then the other text fields.
	if err := AppendSpool(path, Event{Event: StopFailure, TS: 3, Error: big, Message: big}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(b), "\n")
	lines = lines[:len(lines)-1] // trailing empty element
	if len(lines) != 3 {
		t.Fatalf("spool has %d lines, want 3", len(lines))
	}
	for i, l := range lines {
		if len(l) > MaxSpoolLine {
			t.Errorf("line %d is %d bytes > %d", i, len(l), MaxSpoolLine)
		}
	}
	got, err := ReadSpool(path)
	if err != nil || len(got) != 3 {
		t.Fatalf("ReadSpool = %d events, %v", len(got), err)
	}
	if got[0].Raw != nil || got[0].LastMessage != "keep" {
		t.Errorf("event 0: Raw %d bytes, LastMessage %q", len(got[0].Raw), got[0].LastMessage)
	}
	if got[1].Raw != nil || got[1].LastMessage == "" || !utf8.ValidString(got[1].LastMessage) || got[1].PromptHead != "p" {
		t.Errorf("event 1: Raw %d bytes, LastMessage %d bytes (valid %v), PromptHead %q",
			len(got[1].Raw), len(got[1].LastMessage), utf8.ValidString(got[1].LastMessage), got[1].PromptHead)
	}
	if len(lines[1]) < MaxSpoolLine-3 {
		t.Errorf("event 1 cut more than needed: %d bytes", len(lines[1]))
	}
	if !utf8.ValidString(got[2].Error) || !utf8.ValidString(got[2].Message) {
		t.Error("event 2: invalid UTF-8 after cut")
	}
}

func TestSpoolConcurrentAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spool.jsonl")
	const writers, each = 8, 50
	msg := strings.Repeat("m", 4000) // larger than PIPE_BUF: needs the lock
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				if err := AppendSpool(path, Event{Event: Stop, TS: int64(w*each + i), LastMessage: msg}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	got, err := ReadSpool(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != writers*each {
		t.Fatalf("ReadSpool = %d events, want %d (interleaved writes?)", len(got), writers*each)
	}
	seen := map[int64]bool{}
	for _, ev := range got {
		if ev.LastMessage != msg || seen[ev.TS] {
			t.Fatalf("corrupt or duplicate event %d", ev.TS)
		}
		seen[ev.TS] = true
	}
}

func TestDrainSpool(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spool.jsonl")
	if evs, err := DrainSpool(path); err != nil || evs != nil {
		t.Fatalf("DrainSpool(missing) = %v, %v", evs, err)
	}
	for i := range 3 {
		if err := AppendSpool(path, Event{Event: Stop, TS: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	evs, err := DrainSpool(path)
	if err != nil || len(evs) != 3 {
		t.Fatalf("DrainSpool = %d events, %v", len(evs), err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() != 0 {
		t.Errorf("spool not emptied: %v, %v", fi, err)
	}

	// Concurrent appends during drains: every event is drained exactly once.
	const n = 200
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range n {
			if err := AppendSpool(path, Event{Event: Stop, TS: int64(i)}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	seen := map[int64]int{}
	drain := func() {
		evs, err := DrainSpool(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range evs {
			seen[ev.TS]++
		}
	}
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		drain()
	}
	drain()
	if len(seen) != n {
		t.Errorf("drained %d distinct events, want %d", len(seen), n)
	}
	for ts, c := range seen {
		if c != 1 {
			t.Errorf("event %d drained %d times", ts, c)
		}
	}
}
