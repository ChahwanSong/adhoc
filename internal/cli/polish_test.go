package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/selfupdate"
)

func TestReportCommands(t *testing.T) {
	ta := newTestApp(t)
	t0 := time.Now().Add(-2 * time.Hour)
	ta.d.snap = rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "s1", Name: "api"}}}
	ta.d.results = map[string]any{
		rpc.MethodReportsList: rpc.ReportsResult{URL: "http://127.0.0.1:7337", Dirs: []string{"/h/reports"}, Reports: []rpc.ReportView{
			{Path: "/h/reports/gpu.html", Title: "GPU 보고서\x1b[2J", Size: 12_800, ModTime: t0, Session: "s1", Registered: true},
			{Path: "/h/reports/net.html", Title: "network", Size: 900, ModTime: t0},
		}},
		rpc.MethodReportsOpen:  rpc.ReportsOpenResult{Command: []string{"/usr/bin/xdg-open", "/h/reports/net.html"}, URL: "http://127.0.0.1:7337/h/reports/net.html"},
		rpc.MethodReportsServe: rpc.ReportsServeResult{Running: true, URL: "http://127.0.0.1:7337"},
	}
	if code := ta.exec("report", "list"); code != 0 {
		t.Fatalf("report list exit %d: %s", code, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{"#", "TITLE", "GPU 보고서", "12K", "api", "2h", "/h/reports/net.html", "server: http://127.0.0.1:7337"} {
		if !strings.Contains(out, want) {
			t.Errorf("report list lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("report list prints an escape sequence:\n%q", out)
	}
	ta.d.taken()

	// By number, by title part, by path; ambiguous and unknown fail.
	for _, arg := range []string{"2", "netw", "/h/reports/net.html"} {
		if code := ta.exec("report", "open", arg); code != 0 {
			t.Fatalf("report open %s exit %d: %s", arg, code, ta.errb)
		}
		calls := ta.d.taken()
		if !slices.Contains(calls, rpc.MethodReportsOpen+` {"path":"/h/reports/net.html"}`) {
			t.Errorf("report open %s calls %q", arg, calls)
		}
		if !strings.Contains(ta.out.String(), "url: http://127.0.0.1:7337/h/reports/net.html") {
			t.Errorf("report open %s output:\n%s", arg, ta.out)
		}
	}
	for _, arg := range []string{"9", "html", "nothing"} {
		if code := ta.exec("report", "open", arg); code != 1 {
			t.Errorf("report open %s exit %d", arg, code)
		}
	}
	if code := ta.exec("report", "serve"); code != 0 || !strings.Contains(ta.out.String(), "serving reports at http://127.0.0.1:7337") {
		t.Errorf("report serve exit %d:\n%s", code, ta.out)
	}
	if calls := ta.d.taken(); !slices.Contains(calls, rpc.MethodReportsServe+` {"on":true}`) {
		t.Errorf("serve calls %q", calls)
	}
	ta.exec("report", "serve", "--stop")
	if calls := ta.d.taken(); !slices.Contains(calls, rpc.MethodReportsServe+` {"on":false}`) {
		t.Errorf("serve --stop calls %q", calls)
	}
	if code := ta.exec("report", "list", "--json"); code != 0 || !json.Valid(ta.out.Bytes()) {
		t.Errorf("report list --json exit %d: %s", code, ta.out)
	}
	if code := ta.exec("report"); code != 2 {
		t.Errorf("bare report exit %d", code)
	}
	if code := ta.exec("focus", "reports"); code != 0 {
		t.Errorf("focus reports exit %d", code)
	}
	if calls := ta.d.taken(); !slices.Contains(calls, rpc.MethodUIFocus+` {"target":"reports"}`) {
		t.Errorf("focus calls %q", calls)
	}
}

func TestUsageCommand(t *testing.T) {
	ta := newTestApp(t)
	u := rpc.Usage{Input: 1200, Output: 300, CacheRead: 5_000_000, CacheWrite: 800}
	ta.d.results = map[string]any{rpc.MethodUsageGet: rpc.UsageResult{
		Sessions: []rpc.SessionUsage{{ID: "s1", Name: "api", Total: u, Since: rpc.Usage{Output: 300}, Messages: 4}},
		Total:    u, SinceTotal: rpc.Usage{Output: 300}, Today: u, Killed: rpc.Usage{Output: 50},
	}}
	if code := ta.exec("usage", "--since", "24h"); code != 0 {
		t.Fatalf("usage exit %d: %s", code, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{"SINCE 24H", "api", "5.0M", "1.2k", "300", "(all)", "today: 5.0M tokens", "(killed sessions)",
		"TOTAL covers the live sessions only; killed sessions count in the SINCE 24H column"} {
		if !strings.Contains(out, want) {
			t.Errorf("usage lacks %q:\n%s", want, out)
		}
	}
	calls := ta.d.taken()
	var params rpc.UsageParams
	if len(calls) != 1 || json.Unmarshal([]byte(strings.TrimPrefix(calls[0], rpc.MethodUsageGet+" ")), &params) != nil ||
		time.Since(params.Since) < 23*time.Hour || time.Since(params.Since) > 25*time.Hour {
		t.Errorf("usage calls %q", calls)
	}
	if code := ta.exec("usage", "--json"); code != 0 || !json.Valid(ta.out.Bytes()) {
		t.Errorf("usage --json exit %d: %s", code, ta.out)
	}
	if code := ta.exec("usage", "--since", "yesterday-ish"); code != 2 {
		t.Errorf("bad --since exit %d", code)
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 11, 30, 15, 0, 0, 0, time.Local)
	cases := map[string]time.Time{
		"24h":                       now.Add(-24 * time.Hour),
		"90m":                       now.Add(-90 * time.Minute),
		"7d":                        now.Add(-7 * 24 * time.Hour),
		"2026-11-29":                time.Date(2026, 11, 29, 0, 0, 0, 0, time.Local),
		"2026-11-29T10:00:00+09:00": time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC),
	}
	for in, want := range cases {
		got, err := parseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "-1h", "soon", "xd"} {
		if _, err := parseSince(bad, now); err == nil {
			t.Errorf("parseSince(%q) accepted", bad)
		}
	}
}

func TestBGCommands(t *testing.T) {
	ta := newTestApp(t)
	ta.d.results = map[string]any{
		rpc.MethodBGList: rpc.BGListResult{Sessions: []rpc.BGView{
			{ID: "bg-1", Name: "nightly", State: "waiting", WaitingFor: "permission", Cwd: "/h/scan", Attached: "0123456789"},
		}},
		rpc.MethodBGAttach: rpc.NewResult{ID: "0123456789abcdef"},
	}
	if code := ta.exec("bg", "list", "--refresh"); code != 0 {
		t.Fatalf("bg list exit %d: %s", code, ta.errb)
	}
	for _, want := range []string{"bg-1", "nightly", "waiting: permission", "01234567", "/h/scan"} {
		if !strings.Contains(ta.out.String(), want) {
			t.Errorf("bg list lacks %q:\n%s", want, ta.out)
		}
	}
	if calls := ta.d.taken(); !slices.Contains(calls, rpc.MethodBGList+` {"refresh":true}`) {
		t.Errorf("bg list calls %q", calls)
	}
	if code := ta.exec("bg", "attach", "bg-1"); code != 0 || !strings.Contains(ta.out.String(), "attached in session 01234567") {
		t.Errorf("bg attach exit %d: %s", code, ta.out)
	}
	ta.d.results[rpc.MethodBGList] = rpc.BGListResult{Sessions: []rpc.BGView{}, Reason: "claude agents --json not supported"}
	if code := ta.exec("bg", "list"); code != 0 || !strings.Contains(ta.out.String(), "not available: claude agents --json not supported") {
		t.Errorf("unsupported bg list exit %d: %s", code, ta.out)
	}
}

// TestSelfUpdateCommand: --check reports the release and the changelog
// without touching the binary; a plain run replaces it (a temp target and
// a local TLS release server only).
func TestSelfUpdateCommand(t *testing.T) {
	const tag = "v9.10.0"
	asset := fmt.Sprintf("adhoc_%s_linux_%s.tar.gz", tag, runtime.GOARCH)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	body := "\x7fELF new adhoc"
	if err := tw.WriteHeader(&tar.Header{Name: "adhoc", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	tw.Write([]byte(body))
	tw.Close()
	zw.Close()
	archive := buf.Bytes()
	sum := sha256.Sum256(archive)
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/ChahwanSong/adhoc/releases/latest":
			json.NewEncoder(w).Encode(map[string]any{
				"tag_name": tag, "html_url": "https://github.com/ChahwanSong/adhoc/releases/tag/" + tag,
				"assets": []map[string]any{
					{"name": "checksums.txt", "browser_download_url": srv.URL + "/dl/checksums.txt"},
					{"name": asset, "browser_download_url": srv.URL + "/dl/" + asset},
				},
			})
		case "/dl/checksums.txt":
			fmt.Fprintf(w, "%x  %s\n", sum, asset)
		case "/dl/" + asset:
			w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	target := filepath.Join(t.TempDir(), "adhoc")
	if err := os.WriteFile(target, []byte("\x7fELF old adhoc"), 0o755); err != nil {
		t.Fatal(err)
	}
	ta := newTestApp(t)
	ta.updateOptions = func(o *selfupdate.Options) {
		o.APIBase, o.Client, o.Target, o.Timeout = srv.URL, srv.Client(), target, 10*time.Second
	}
	if code := ta.exec("self-update", "--check"); code != 0 {
		t.Fatalf("self-update --check exit %d: %s", code, ta.errb)
	}
	for _, want := range []string{"adhoc v9.9.9 -> v9.10.0 available", "changelog: https://github.com/ChahwanSong/adhoc/releases/tag/v9.10.0"} {
		if !strings.Contains(ta.out.String(), want) {
			t.Errorf("--check lacks %q:\n%s", want, ta.out)
		}
	}
	if b, _ := os.ReadFile(target); string(b) != "\x7fELF old adhoc" {
		t.Fatalf("--check changed the binary: %q", b)
	}
	if code := ta.exec("self-update"); code != 0 {
		t.Fatalf("self-update exit %d: %s", code, ta.errb)
	}
	for _, want := range []string{"updated " + target + ": v9.9.9 -> v9.10.0", "plugin is reinstalled", "changelog:"} {
		if !strings.Contains(ta.out.String(), want) {
			t.Errorf("self-update lacks %q:\n%s", want, ta.out)
		}
	}
	if b, _ := os.ReadFile(target); string(b) != body {
		t.Errorf("binary after update = %q", b)
	}
	if code := ta.exec("self-update", "extra"); code != 2 {
		t.Errorf("self-update extra exit %d", code)
	}
}

func TestUpdateVerb(t *testing.T) {
	for _, c := range []struct{ cur, to, want string }{
		{"v9.9.9", "v9.10.0", "updated"},
		{"v0.10.1-2-g16374fe", "v0.10.0", "downgraded"},
		{"dev", "v0.10.1", "updated"},
	} {
		if got := updateVerb(c.cur, c.to); got != c.want {
			t.Errorf("updateVerb(%q, %q) = %q, want %q", c.cur, c.to, got, c.want)
		}
	}
}
