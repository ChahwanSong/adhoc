package claude

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/store"
)

const (
	fixtureDangling = fixtureDir + "/transcript-tail-after-sigkill-dangling-tool_use.jsonl"
	fixtureSighup   = fixtureDir + "/transcript-tail-after-sighup-exit137.jsonl"
	fixtureFull     = fixtureDir + "/transcript-full-session-redacted.jsonl"
)

// Synthetic transcript records, shaped like the identity fixtures.
const (
	recMeta       = `{"type":"last-prompt","lastPrompt":"hi","sessionId":"s"}`
	recCost       = `{"type":"cost-state","sessionId":"s","totalCostUSD":0.01}`
	recPrompt     = `{"type":"user","isSidechain":false,"message":{"role":"user","content":"Run ls then say done"}}`
	recThinkTool  = `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"..."}]}}`
	recToolUse    = `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"ls"}}]}}`
	recToolResult = `{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"a b"}]}}`
	recText       = `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`
	recStopHook   = `{"type":"system","subtype":"stop_hook_summary","isSidechain":false}`
	recDuration   = `{"type":"system","subtype":"turn_duration","durationMs":1394}`
	recEscText    = `{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user for tool use]"}]}}`
	recEscMixed   = `{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","is_error":true,"content":"The user doesn't want to proceed"},{"type":"text","text":"[Request interrupted by user for tool use]"}]}}`
	recSideTool   = `{"type":"assistant","isSidechain":true,"message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_9","name":"Read","input":{}}]}}`
)

var completeTurn = []string{recMeta, recPrompt, recToolUse, recToolResult, recText, recStopHook, recDuration, recCost}

// writeTranscript writes lines (newline-terminated) to a file in a temp
// dir and returns its path.
func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.jsonl")
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// copyFixture copies a fixture into a temp file, appends extra and returns
// the copy's path.
func copyFixture(t *testing.T, fixture string, extra []byte) string {
	t.Helper()
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), filepath.Base(fixture))
	if err := os.WriteFile(p, append(data, extra...), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func checkInterrupted(t *testing.T, path string, want bool, wantReason string) {
	t.Helper()
	got, reason, err := Interrupted(path)
	if err != nil {
		t.Fatalf("Interrupted(%s): %v", filepath.Base(path), err)
	}
	if got != want || reason != wantReason {
		t.Fatalf("Interrupted(%s) = %v, %q; want %v, %q", filepath.Base(path), got, reason, want, wantReason)
	}
}

func TestInterruptedDanglingToolUse(t *testing.T) {
	checkInterrupted(t, fixtureDangling, true, "dangling tool_use")

	// A tool_use split from its thinking block, and a thinking block whose
	// tool_use record never made it to disk, are dangling too.
	checkInterrupted(t, writeTranscript(t, recPrompt, recThinkTool, recToolUse, recMeta, recCost), true, ReasonDanglingToolUse)
	checkInterrupted(t, writeTranscript(t, recPrompt, recThinkTool), true, ReasonDanglingToolUse)
	// A second tool call in the same turn, after a completed first one.
	checkInterrupted(t, writeTranscript(t, recPrompt, recToolUse, recToolResult, recToolUse), true, ReasonDanglingToolUse)
}

func TestInterruptedToolResultNoReply(t *testing.T) {
	checkInterrupted(t, fixtureSighup, true, "tool_result without reply")
	checkInterrupted(t, writeTranscript(t, recPrompt, recToolUse, recToolResult, recMeta), true, ReasonToolResultNoReply)
}

func TestNotInterruptedCompleteTurn(t *testing.T) {
	cases := map[string][]string{
		"complete turn":       completeTurn,
		"text only":           {recPrompt, recText, recStopHook},
		"esc marker":          {recPrompt, recToolUse, recToolResult, recEscText},
		"esc mixed message":   {recPrompt, recToolUse, recEscMixed},
		"unanswered prompt":   {recPrompt, recText, recPrompt},
		"sidechain tool_use":  {recPrompt, recText, recSideTool},
		"metadata only":       {recMeta, recCost},
		"empty":               nil,
		"after resumed crash": {recPrompt, recToolUse, recToolResult, recText, recPrompt, recToolUse, recToolResult, recText},
	}
	for name, lines := range cases {
		t.Run(name, func(t *testing.T) {
			checkInterrupted(t, writeTranscript(t, lines...), false, "")
		})
	}
	t.Run("full fixture", func(t *testing.T) {
		checkInterrupted(t, fixtureFull, false, "")
	})
}

func TestInterruptedSkipsCorruptTail(t *testing.T) {
	half := []byte(`{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"te`)
	nuls := bytes.Repeat([]byte{0}, 4096)
	tails := map[string][]byte{
		"nuls":           nuls,
		"half line":      half,
		"nuls then half": append(append([]byte{}, nuls...), half...),
		"half then nuls": append(append(append([]byte{}, half...), nuls...), '\n'),
	}
	for name, tail := range tails {
		t.Run(name, func(t *testing.T) {
			checkInterrupted(t, copyFixture(t, fixtureDangling, tail), true, ReasonDanglingToolUse)
			checkInterrupted(t, copyFixture(t, fixtureSighup, tail), true, ReasonToolResultNoReply)
			checkInterrupted(t, copyFixture(t, fixtureFull, tail), false, "")
		})
	}
	t.Run("records after nul region", func(t *testing.T) {
		// A NUL hole in the middle of the file (no newline before it) must
		// not hide the records written after it.
		extra := append(append(append([]byte{}, half...), nuls...), []byte(recToolUse+"\n")...)
		checkInterrupted(t, copyFixture(t, fixtureFull, extra), true, ReasonDanglingToolUse)
	})
}

func TestInterruptedReadsOnlyTail(t *testing.T) {
	// Filler records well past the window, then the interesting tail: the
	// result must come from the tail alone.
	filler := make([]string, 0, 10000)
	for len(filler) < cap(filler) {
		filler = append(filler, recCost)
	}
	p := writeTranscript(t, append(filler, recPrompt, recToolUse)...)
	if fi, _ := os.Stat(p); fi.Size() <= 2*TailWindow {
		t.Fatalf("filler too small: %d bytes", fi.Size())
	}
	checkInterrupted(t, p, true, ReasonDanglingToolUse)

	// The window boundary falls inside a dangling tool_use record from the
	// head of the file: the partial line is dropped, not misread.
	p = writeTranscript(t, append(append([]string{recPrompt, recToolUse}, filler...), recPrompt, recText)...)
	checkInterrupted(t, p, false, "")
}

func TestInterruptedWindowStartsOnLineBoundary(t *testing.T) {
	// The window starts right after a newline, on the dangling tool_use;
	// only metadata follows it. Dropping that first line as "partial"
	// would wrongly report the session as not interrupted.
	head := recPrompt + "\n"
	first := recToolUse + "\n"
	const open, closing = `{"type":"cost-state","pad":"`, `"}` + "\n"
	fill := TailWindow - len(first) - len(open) - len(closing)
	content := head + first + open + strings.Repeat("x", fill) + closing
	if len(content)-len(head) != TailWindow {
		t.Fatalf("window math: %d", len(content)-len(head))
	}
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	checkInterrupted(t, p, true, ReasonDanglingToolUse)
}

func TestInterruptedHugeLastRecord(t *testing.T) {
	// A single record larger than the window (a big tool_result) leaves
	// nothing to classify: that is an error, not "not interrupted".
	big := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"` +
		strings.Repeat("x", TailWindow+10) + `"}]}}`
	p := writeTranscript(t, recPrompt, recToolUse, big)
	if got, _, err := Interrupted(p); err == nil {
		t.Fatalf("Interrupted = %v, nil; want an error", got)
	}
}

func TestInterruptedMissingFile(t *testing.T) {
	if _, _, err := Interrupted(filepath.Join(t.TempDir(), "nope.jsonl")); err == nil {
		t.Fatal("missing transcript: want error")
	}
	if _, _, err := Interrupted(t.TempDir()); err == nil {
		t.Fatal("directory: want error")
	}
}

func TestClassify(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "projects", "-w-p")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(uuid string, lines ...string) string {
		t.Helper()
		data, err := os.ReadFile(writeTranscript(t, lines...))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(proj, uuid+".jsonl")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const (
		uComplete = "11111111-1111-4111-8111-111111111111"
		uDangling = "22222222-2222-4222-8222-222222222222"
		uNone     = "33333333-3333-4333-8333-333333333333"
		uHuge     = "44444444-4444-4444-8444-444444444444"
	)
	put(uComplete, completeTurn...)
	put(uDangling, recPrompt, recToolUse)
	put(uHuge, recPrompt, `{"type":"user","message":{"content":"`+strings.Repeat("x", TailWindow+1)+`"}}`)
	outside := writeTranscript(t, recPrompt, recToolUse, recToolResult) // not under home

	cases := []struct {
		name   string
		s      store.Session
		want   RestoreKind
		reason string
	}{
		{"no transcript", store.Session{ClaudeSessionID: uNone, Status: "idle"}, RestoreFresh, ReasonNoTranscript},
		{"no transcript working", store.Session{ClaudeSessionID: uNone, Status: "working"}, RestoreFresh, ReasonNoTranscript},
		{"working", store.Session{ClaudeSessionID: uComplete, Status: "working"}, RestoreInterrupted, ReasonStatusWorking},
		{"working background complete", store.Session{ClaudeSessionID: uComplete, Status: "working", StatusDetail: "background"}, RestoreResumable, ""},
		{"working background dangling", store.Session{ClaudeSessionID: uDangling, Status: "working", StatusDetail: "background"}, RestoreInterrupted, ReasonDanglingToolUse},
		{"working auto-compacting", store.Session{ClaudeSessionID: uComplete, Status: "working", StatusDetail: "auto-compacting"}, RestoreInterrupted, ReasonStatusWorking},
		{"working compacting complete", store.Session{ClaudeSessionID: uComplete, Status: "working", StatusDetail: "compacting"}, RestoreResumable, ""},
		{"working compacting dangling", store.Session{ClaudeSessionID: uDangling, Status: "working", StatusDetail: "compacting"}, RestoreInterrupted, ReasonDanglingToolUse},
		{"needs input", store.Session{ClaudeSessionID: uComplete, Status: "needs_input", StatusDetail: "permission: Bash"}, RestoreInterrupted, ReasonStatusNeedsInput},
		{"needs input question", store.Session{ClaudeSessionID: uComplete, Status: "needs_input", StatusDetail: "question"}, RestoreInterrupted, ReasonStatusNeedsInput},
		{"needs input waiting", store.Session{ClaudeSessionID: uComplete, Status: "needs_input"}, RestoreInterrupted, ReasonStatusNeedsInput},
		{"needs input trust complete", store.Session{ClaudeSessionID: uComplete, Status: "needs_input", StatusDetail: "trust"}, RestoreResumable, ""},
		{"needs input dialog complete", store.Session{ClaudeSessionID: uComplete, Status: "needs_input", StatusDetail: "dialog"}, RestoreResumable, ""},
		{"needs input dialog dangling", store.Session{ClaudeSessionID: uDangling, Status: "needs_input", StatusDetail: "dialog"}, RestoreInterrupted, ReasonDanglingToolUse},
		{"idle complete", store.Session{ClaudeSessionID: uComplete, Status: "idle"}, RestoreResumable, ""},
		{"done complete", store.Session{ClaudeSessionID: uComplete, Status: "done"}, RestoreResumable, ""},
		{"idle dangling", store.Session{ClaudeSessionID: uDangling, Status: "idle"}, RestoreInterrupted, ReasonDanglingToolUse},
		{"exited dangling", store.Session{ClaudeSessionID: uDangling, Status: "exited", StatusDetail: "signal 9"}, RestoreInterrupted, ReasonDanglingToolUse},
		{"empty status dangling", store.Session{ClaudeSessionID: uDangling}, RestoreInterrupted, ReasonDanglingToolUse},
		{"falls back to ID", store.Session{ID: uDangling, Status: "idle"}, RestoreInterrupted, ReasonDanglingToolUse},
		{"stored path wins", store.Session{ClaudeSessionID: uComplete, TranscriptPath: outside, Status: "idle"}, RestoreInterrupted, ReasonToolResultNoReply},
		{"stale stored path", store.Session{ClaudeSessionID: uComplete, TranscriptPath: filepath.Join(home, "gone.jsonl"), Status: "idle"}, RestoreResumable, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Classify(c.s, home); got != c.want {
				t.Fatalf("Classify = %q, want %q", got, c.want)
			}
			got, reason := ClassifyReason(c.s, home)
			if got != c.want || reason != c.reason {
				t.Fatalf("ClassifyReason = %q, %q; want %q, %q", got, reason, c.want, c.reason)
			}
		})
	}

	t.Run("unreadable tail", func(t *testing.T) {
		got, reason := ClassifyReason(store.Session{ClaudeSessionID: uHuge, Status: "idle"}, home)
		if got != RestoreResumable || !strings.HasPrefix(reason, "transcript unreadable: ") {
			t.Fatalf("ClassifyReason = %q, %q; want resumable, transcript unreadable", got, reason)
		}
	})
}
