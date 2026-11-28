package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/store"
)

// TailWindow is how many bytes at the end of a transcript Interrupted reads.
const TailWindow = 256 << 10

// Interrupted reasons.
const (
	ReasonDanglingToolUse   = "dangling tool_use"         // assistant tool_use with no tool_result after it
	ReasonToolResultNoReply = "tool_result without reply" // tool_result not followed by an assistant message
	ReasonStatusWorking     = "last status working"       // Classify: the stored status was Working
	ReasonStatusNeedsInput  = "last status needs_input"   // Classify: the stored status was NeedsInput
	ReasonNoTranscript      = "no transcript"             // Classify: RestoreFresh
)

// userInterruptMarker prefixes the text claude records when the user
// presses Esc mid-turn ("[Request interrupted by user]", "... for tool use]").
const userInterruptMarker = "[Request interrupted by user"

// Interrupted reports whether the transcript at transcriptPath ends in the
// middle of a turn, the way it does after claude was killed (SIGKILL: the
// last record is an assistant tool_use with no result; SIGHUP / tmux
// kill-server: the last record is claude's own "Exit code 137" tool_result
// with no assistant reply; see testdata/fixtures/identity).
//
// Only user and assistant records of the main conversation count; claude's
// metadata records (last-prompt, cost-state, system, ...) and sidechain
// records are skipped. The tail of an assistant turn is the run of
// assistant records at the end (claude writes one record per content
// block): it is dangling when any of them holds a tool_use block or has
// stop_reason "tool_use". A final user record is unanswered when it holds a
// tool_result and is not claude's "[Request interrupted by user ...]"
// marker (the user pressed Esc, so nothing is pending). A final plain user
// prompt is not reported: its interruption is caught by the stored status.
//
// At most the last TailWindow bytes are read. Parsing is tolerant: lines
// that are not valid JSON (a half-written last line, NUL padding left by a
// power loss) are skipped. A transcript whose tail holds no conversation
// record yields (false, "", nil) when the whole file was read, and an error
// when the window cut into a record larger than TailWindow, since nothing
// can be concluded then.
func Interrupted(transcriptPath string) (bool, string, error) {
	data, cut, err := readTail(transcriptPath, TailWindow)
	if err != nil {
		return false, "", err
	}
	var (
		found     bool
		lastRole  string // "user" | "assistant"
		toolTail  bool   // the trailing assistant run asked for a tool
		resultEnd bool   // the last user record holds a tool_result
	)
	for _, line := range splitRecords(data) {
		var r record
		if json.Unmarshal(line, &r) != nil || r.IsSidechain || r.Message == nil {
			continue
		}
		if r.Type != "user" && r.Type != "assistant" {
			continue
		}
		blocks := r.Message.blocks()
		found = true
		switch r.Type {
		case "assistant":
			if lastRole != "assistant" {
				toolTail = false
			}
			lastRole = "assistant"
			if r.Message.StopReason == "tool_use" {
				toolTail = true
			}
			for _, b := range blocks {
				if b.Type == "tool_use" {
					toolTail = true
				}
			}
		case "user":
			lastRole = "user"
			resultEnd = false
			userInterrupt := false
			for _, b := range blocks {
				switch b.Type {
				case "tool_result":
					resultEnd = true
				case "text":
					if strings.HasPrefix(b.Text, userInterruptMarker) {
						userInterrupt = true
					}
				}
			}
			if userInterrupt {
				resultEnd = false
			}
		}
	}
	switch {
	case !found && cut:
		return false, "", fmt.Errorf("claude: no complete conversation record in the last %d bytes of %s", TailWindow, transcriptPath)
	case lastRole == "assistant" && toolTail:
		return true, ReasonDanglingToolUse, nil
	case lastRole == "user" && resultEnd:
		return true, ReasonToolResultNoReply, nil
	}
	return false, "", nil
}

// record is the subset of a transcript line Interrupted reads.
type record struct {
	Type        string   `json:"type"`
	IsSidechain bool     `json:"isSidechain"`
	Message     *message `json:"message"`
}

type message struct {
	StopReason string          `json:"stop_reason"`
	Content    json.RawMessage `json:"content"`
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// blocks returns the content blocks of m. A plain string content (a typed
// prompt) is returned as one text block; unparsable content as none.
func (m *message) blocks() []contentBlock {
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return []contentBlock{{Type: "text", Text: s}}
	}
	var bs []contentBlock
	if json.Unmarshal(m.Content, &bs) != nil {
		return nil
	}
	return bs
}

// readTail returns at most the last n bytes of the file at path. When the
// file is longer than n, cut is true and the leading partial line is
// dropped.
func readTail(path string, n int64) (data []byte, cut bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !fi.Mode().IsRegular() {
		return nil, false, fmt.Errorf("claude: %s is not a regular file", path)
	}
	off := int64(0)
	if size := fi.Size(); size > n {
		off, cut = size-n, true
	}
	data, err = io.ReadAll(io.NewSectionReader(f, off, n))
	if err != nil {
		return nil, false, err
	}
	if cut {
		// The byte before the window decides whether data starts on a line
		// boundary; reading one extra byte is simpler than guessing.
		var prev [1]byte
		if _, err := f.ReadAt(prev[:], off-1); err != nil {
			return nil, false, err
		}
		if prev[0] != '\n' {
			i := bytes.IndexByte(data, '\n')
			if i < 0 {
				return nil, true, nil
			}
			data = data[i+1:]
		}
	}
	return data, cut, nil
}

// splitRecords splits JSONL data into candidate records. NUL bytes count
// as separators too: valid JSON never holds a raw NUL, so this recovers
// records that follow a NUL-padded region left by a power loss.
func splitRecords(data []byte) [][]byte {
	fields := bytes.FieldsFunc(data, func(r rune) bool { return r == '\n' || r == 0 })
	out := fields[:0]
	for _, f := range fields {
		if f = bytes.TrimSpace(f); len(f) > 0 {
			out = append(out, f)
		}
	}
	return out
}

// RestoreKind is how a session that lost its process is brought back.
type RestoreKind string

// RestoreKind values.
const (
	// RestoreInterrupted: claude was mid-turn; relaunch with --resume and
	// the resume prompt.
	RestoreInterrupted RestoreKind = "interrupted"
	// RestoreResumable: a transcript exists and the last turn completed;
	// relaunch with --resume (lazily under the "active" policy).
	RestoreResumable RestoreKind = "resumable"
	// RestoreFresh: no transcript (never prompted); relaunch with
	// --session-id, never --resume.
	RestoreFresh RestoreKind = "fresh"
)

// Stored status values Classify reads. They mirror status.Working,
// status.NeedsInput, status.DetailCompacting, status.DetailBackground and
// the screen kinds screen.KindTrust and screen.KindDialog; package status
// imports this package, so they cannot be referenced directly
// (interrupt_status_test.go checks they agree).
const (
	statusWorking    = "working"
	statusNeedsInput = "needs_input"
	detailCompacting = "compacting"
	detailBackground = "background"
	detailTrust      = "trust"
	detailDialog     = "dialog"
)

// Classify decides how to restore s; see ClassifyReason.
func Classify(s store.Session, claudeHome string) RestoreKind {
	k, _ := ClassifyReason(s, claudeHome)
	return k
}

// ClassifyReason decides how to restore s, whose process is gone, and
// says why (empty for RestoreResumable without a finding).
//
// The transcript is s.TranscriptPath when that is a regular file, else
// FindTranscript(claudeHome, s.ClaudeSessionID) (s.ID when the claude id is
// empty). Without one the session is RestoreFresh whatever its status:
// --resume would fail with "No conversation found".
//
// Otherwise the session is RestoreInterrupted when its last stored status
// is NeedsInput with a permission prompt or question open (a tool call is
// pending) or Working inside a turn ("auto-compacting" included). Some of
// those statuses say nothing about a pending turn, so the transcript
// decides for them: NeedsInput "trust" or "dialog" (claude's startup trust
// dialog or a settings dialog, shown between turns), Working "compacting"
// (a manual /compact runs between turns) and Working "background" (the
// turn ended cleanly with a background shell still running, often a dev
// server or watcher that never reports back; it died with the process, but
// the turn itself is complete). For any other status the transcript tail
// decides (Interrupted); an unreadable tail yields RestoreResumable, so a
// session is never auto-prompted on a guess.
func ClassifyReason(s store.Session, claudeHome string) (RestoreKind, string) {
	path, ok := transcriptFor(s, claudeHome)
	if !ok {
		return RestoreFresh, ReasonNoTranscript
	}
	switch {
	case s.Status == statusNeedsInput && s.StatusDetail != detailTrust && s.StatusDetail != detailDialog:
		return RestoreInterrupted, ReasonStatusNeedsInput
	case s.Status == statusWorking && s.StatusDetail != detailCompacting && s.StatusDetail != detailBackground:
		return RestoreInterrupted, ReasonStatusWorking
	}
	interrupted, reason, err := Interrupted(path)
	if err != nil {
		return RestoreResumable, "transcript unreadable: " + err.Error()
	}
	if interrupted {
		return RestoreInterrupted, reason
	}
	return RestoreResumable, ""
}

// transcriptFor returns the transcript file of s, if any.
func transcriptFor(s store.Session, claudeHome string) (string, bool) {
	if s.TranscriptPath != "" {
		if fi, err := os.Stat(s.TranscriptPath); err == nil && fi.Mode().IsRegular() {
			return s.TranscriptPath, true
		}
	}
	id := s.ClaudeSessionID
	if id == "" {
		id = s.ID
	}
	return FindTranscript(claudeHome, id)
}
