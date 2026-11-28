package hook

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestParseBackgroundTaskTypes: only subagent entries keep a Stop working;
// a background shell (which claude does not take a turn for) does not.
func TestParseBackgroundTaskTypes(t *testing.T) {
	env := envFunc(nil)
	for _, tc := range []struct {
		tasks string
		want  int
	}{
		{`[{"id":"a","type":"subagent","status":"running"},{"id":"b","type":"local_bash","status":"running"}]`, 1},
		{`[{"id":"b","type":"shell","status":"running"}]`, 0},
		{`[{"id":"a","type":"subagent","status":"completed"}]`, 1},
		{`[{"id":"a"},"bare-id"]`, 2},
		{`{"a":{"type":"subagent"},"b":{"type":"shell"}}`, 1},
		{`3`, 3},
	} {
		ev, err := Parse("Stop", []byte(`{"background_tasks":`+tc.tasks+`}`), env, 10, time.Now())
		if err != nil || ev.BackgroundTasks != tc.want {
			t.Errorf("background_tasks %s = %d (%v), want %d", tc.tasks, ev.BackgroundTasks, err, tc.want)
		}
	}
}

func TestParseCompactTrigger(t *testing.T) {
	ev, err := Parse("PreCompact", []byte(`{"trigger":"auto"}`), envFunc(nil), 10, time.Now())
	if err != nil || ev.Trigger != TriggerAuto {
		t.Errorf("PreCompact = %+v, %v", ev, err)
	}
}

func TestEventClip(t *testing.T) {
	long := strings.Repeat("é", 5000)
	ev := Event{Event: "Stop", LastMessage: long, Message: long, Error: long, PromptHead: long,
		SessionID: long, TranscriptPath: long, ToolName: long, Raw: bytes.Repeat([]byte("x"), MaxSpoolLine+1)}.Clip()
	if len(ev.LastMessage) > MaxLastMessage || len(ev.Message) > MaxLastMessage || len(ev.Error) > MaxLastMessage {
		t.Errorf("message fields not clipped: %d %d %d", len(ev.LastMessage), len(ev.Message), len(ev.Error))
	}
	if len(ev.PromptHead) > MaxPromptHead || len(ev.SessionID) > MaxField || len(ev.TranscriptPath) > MaxField || len(ev.ToolName) > MaxField {
		t.Errorf("fields not clipped: %d %d %d %d", len(ev.PromptHead), len(ev.SessionID), len(ev.TranscriptPath), len(ev.ToolName))
	}
	if ev.Raw != nil {
		t.Errorf("oversized Raw kept (%d bytes)", len(ev.Raw))
	}
	if !strings.HasPrefix(long, ev.LastMessage) || ev.LastMessage == "" {
		t.Error("clip did not cut on a rune boundary")
	}
}

// TestHookBusyAnswerSpools: a daemon that cannot take the event answers
// BusyAnswer; the hook spools it for a later replay.
func TestHookBusyAnswerSpools(t *testing.T) {
	getenv, p := testEnv(t, nil)
	d := &fakeDaemon{err: errors.New(BusyAnswer)}
	serve(t, p.CtlSocket, d)
	Run([]string{"Stop"}, strings.NewReader(stopPayload), &bytes.Buffer{}, getenv)
	if evs, _ := ReadSpool(p.SpoolFile); len(evs) != 1 {
		t.Fatalf("spooled %d events after a busy answer, want 1", len(evs))
	}
}

func TestSpoolCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spool.jsonl")
	if err := os.WriteFile(path, bytes.Repeat([]byte("\n"), MaxSpoolSize), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AppendSpool(path, Event{Event: Stop, TS: 1}); !errors.Is(err, ErrSpoolFull) {
		t.Fatalf("AppendSpool on a full spool = %v, want ErrSpoolFull", err)
	}
	if fi, _ := os.Stat(path); fi.Size() != MaxSpoolSize {
		t.Errorf("full spool grew to %d bytes", fi.Size())
	}
	evs, err := DrainSpool(path)
	if err != nil || len(evs) != 0 {
		t.Fatalf("DrainSpool = %v, %v", evs, err)
	}
	if err := AppendSpool(path, Event{Event: Stop, TS: 1}); err != nil {
		t.Fatalf("AppendSpool after drain: %v", err)
	}
}

// TestSpoolDoesNotRecreateRemovedHome: a late hook must not bring back a
// deleted state tree (e.g. a test's temp ADHOC_HOME); only the spool's own
// directory is created.
func TestSpoolDoesNotRecreateRemovedHome(t *testing.T) {
	root := t.TempDir()
	gone := filepath.Join(root, "gone", "state", "spool.jsonl")
	if err := AppendSpool(gone, Event{Event: SessionEnd, TS: 1}); err == nil {
		t.Fatal("AppendSpool recreated a removed home")
	}
	if _, err := os.Stat(filepath.Join(root, "gone")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("home dir exists after a failed append: %v", err)
	}
	leaf := filepath.Join(root, "state", "spool.jsonl")
	if err := AppendSpool(leaf, Event{Event: SessionEnd, TS: 1}); err != nil {
		t.Fatalf("AppendSpool with a missing leaf dir: %v", err)
	}
}
