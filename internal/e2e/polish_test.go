//go:build e2e

package e2e

// v0.9 end to end: the Reports tab (a session's Write of an .html file
// appears, Enter opens it through the opener, s starts the 127.0.0.1
// server, y copies the URL through OSC 52 into tmux's clipboard), token
// usage in the sidebar and `adhoc usage`, and the "Claude BG" section fed
// by a fake `claude agents --json` (Enter attaches a background session
// as an adhoc session of kind bg).

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

func TestReportsTabAndUsage(t *testing.T) {
	root := t.TempDir()
	opened := filepath.Join(root, "opened.log")
	opener := filepath.Join(root, "opener.sh")
	if err := os.WriteFile(opener, []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> "+opened+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := New(t, WithEnv("ADHOC_OPENER="+opener), WithConfig("[reports]\nport = 0\n"))
	id := h.NewSession("writer")
	h.WaitSession(id, 15*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" })

	// The session writes a report into its cwd's reports/.
	h.SessionLine(id, "/fake write reports/2026-11-30-gpu.html 분기 GPU 보고서")
	report := filepath.Join(h.Work, "reports", "2026-11-30-gpu.html")
	s := h.WaitState(func(s rpc.Snapshot) bool {
		for _, r := range s.Reports {
			if r.Path == report && r.Session == id && r.Registered {
				return true
			}
		}
		return false
	}, 15*time.Second)
	if s.ReportsURL != "" {
		t.Errorf("server running before s: %q", s.ReportsURL)
	}

	// The turn's usage reaches the snapshot, the detail panel and the
	// header.
	h.WaitSession(id, 15*time.Second, func(v rpc.SessionView) bool {
		return v.Usage != nil && v.Usage.Total() == 1200+300+5000+800
	})
	h.Keys("M-s")
	h.WaitState(func(s rpc.Snapshot) bool { return s.Focus == rpc.FocusSidebar }, 5*time.Second)
	h.WaitSidebar("usage in the panel and header", 10*time.Second, func(sb string) bool {
		return strings.Contains(sb, "tokens 7.3k") && strings.Contains(sb, "7.3k today")
	})
	out := h.MustCLI("usage")
	if !strings.Contains(out, "writer") || !strings.Contains(out, "7.3k") {
		t.Errorf("adhoc usage:\n%s", out)
	}

	// M-e opens the Reports tab with the report selected.
	h.Keys("M-e")
	sb := h.WaitSidebar("the Reports tab", 10*time.Second, func(sb string) bool {
		return strings.Contains(sb, "분기 GPU 보고서") && strings.Contains(sb, "writer")
	})
	if !strings.Contains(sb, "Reports 1") {
		t.Errorf("tab line lacks the Reports count:\n%s", sb)
	}
	h.Keys("Enter")
	h.WaitFor("the opener to run", 10*time.Second, func() bool {
		b, _ := os.ReadFile(opened)
		return strings.TrimSpace(string(b)) == report
	})

	// s starts the server; its URL shows and serves the report.
	h.Keys("s")
	s = h.WaitState(func(s rpc.Snapshot) bool { return strings.HasPrefix(s.ReportsURL, "http://127.0.0.1:") }, 10*time.Second)
	// The sidebar shows only scheme and host:port: the URL's path is the
	// server's capability token, never drawn on screen.
	hostPort, token, _ := strings.Cut(strings.TrimPrefix(s.ReportsURL, "http://"), "/")
	h.WaitSidebar("the server URL", 10*time.Second, func(sb string) bool {
		return strings.Contains(sb, "http://"+hostPort+"/") && (token == "" || !strings.Contains(sb, token))
	})
	var url string
	for _, r := range s.Reports {
		if r.Path == report {
			url = r.URL
		}
	}
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "분기 GPU 보고서") {
		t.Errorf("GET %s = %d %q", url, resp.StatusCode, body)
	}

	// y copies the URL with OSC 52: tmux (set-clipboard on) keeps it in
	// a paste buffer.
	h.Keys("y")
	h.WaitFor("the URL in tmux's buffer", 10*time.Second, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		buf, err := h.Inner.Run(ctx, "show-buffer")
		return err == nil && strings.TrimSpace(buf) == url
	})

	// The CLI sees the same reports and opens one by number.
	if out := h.MustCLI("report", "list"); !strings.Contains(out, report) || !strings.Contains(out, "server: "+s.ReportsURL) {
		t.Errorf("adhoc report list:\n%s", out)
	}
	if out := h.MustCLI("report", "open", "1"); !strings.Contains(out, "url: "+url) {
		t.Errorf("adhoc report open:\n%s", out)
	}
	h.Keys("s")
	h.WaitState(func(s rpc.Snapshot) bool { return s.ReportsURL == "" }, 10*time.Second)
}

func TestClaudeBGSection(t *testing.T) {
	root := t.TempDir()
	fixture := filepath.Join(root, "agents.json")
	scan := filepath.Join(root, "scan")
	if err := os.MkdirAll(scan, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"agents":[{"id":"bg-7","sessionId":"7d6e8a5c-3f0e-4a59-9a39-5a1d2b7c9e17","name":"nightly-scan","kind":"background",` +
		`"state":"working","cwd":"` + scan + `"},{"id":"cli-1","name":"terminal","kind":"interactive"}]}`
	if err := os.WriteFile(fixture, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	h := New(t, WithEnv("FAKECLAUDE_AGENTS="+fixture))
	other := h.NewSession("plain")
	h.WaitSession(other, 15*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" })
	h.WaitState(func(s rpc.Snapshot) bool { return len(s.BG) == 1 && s.BG[0].ID == "bg-7" }, 15*time.Second)
	if out := h.MustCLI("bg", "list"); !strings.Contains(out, "nightly-scan") || strings.Contains(out, "terminal") {
		t.Errorf("adhoc bg list:\n%s", out)
	}

	// The folded section under the sessions; j past the last session
	// enters it, Enter unfolds, j Enter attaches.
	focusSidebar(h, "M-s", "plain")
	h.WaitSidebar("the folded section", 10*time.Second, func(sb string) bool {
		return strings.Contains(sb, "▸ Claude BG 1") && !strings.Contains(sb, "nightly-scan")
	})
	h.Keys("G", "j", "Enter")
	h.WaitSidebar("the unfolded section", 10*time.Second, func(sb string) bool {
		return strings.Contains(sb, "▾ Claude BG 1") && strings.Contains(sb, "nightly-scan")
	})
	h.Keys("j", "Enter")
	s := h.WaitState(func(s rpc.Snapshot) bool {
		return len(s.BG) == 1 && s.BG[0].Attached != "" && s.Shown == s.BG[0].Attached
	}, 15*time.Second)
	bgID := s.BG[0].Attached
	v, _ := Session(s, bgID)
	if v.Kind != rpc.KindBG || v.Name != "nightly-scan" || v.Cwd != scan {
		t.Errorf("bg session = %+v", v)
	}
	h.WaitFor("claude attach started", 10*time.Second, func() bool { return len(h.StartsFor(bgID)) == 1 })
	if argv := h.StartsFor(bgID)[0].Argv; !slices.Equal(argv, []string{"attach", "bg-7"}) {
		t.Errorf("bg session argv = %q", argv)
	}
	h.WaitFor("the attach client on screen", 10*time.Second, func() bool {
		return strings.Contains(h.Screen(), "attach bg-7")
	})
	// Killing it only ends the attach client; claude agents was never
	// asked to change anything.
	h.MustCLI("kill", bgID, "--yes")
	h.WaitState(func(s rpc.Snapshot) bool { _, ok := Session(s, bgID); return !ok }, 10*time.Second)
	calls, _ := os.ReadFile(h.FakeLog + ".agents")
	for _, l := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		if l != "" && !strings.Contains(l, `"argv":["agents","--json"]`) {
			t.Errorf("agents call %s", l)
		}
	}
}
