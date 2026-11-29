package reports

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const secret = "TOP-SECRET-CONTENT"

// startServer starts s and stops it when the test ends.
func startServer(t *testing.T, s *Server) string {
	t.Helper()
	base, err := s.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Stop(ctx); err != nil {
			t.Errorf("Stop: %v", err)
		}
	})
	return base
}

// rawGet sends target verbatim as the request-target (no client-side
// cleaning or escaping) and returns the status code and body.
func rawGet(t *testing.T, addr, target, host string) (int, string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "GET "+target+" HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("GET %q: %v", target, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// confinementFixture lays out a root, a registered file outside it, and
// secrets reachable only by escaping.
type confinementFixture struct {
	root, outside, registered, regLink string
}

func newConfinementFixture(t *testing.T) confinementFixture {
	t.Helper()
	base := t.TempDir()
	f := confinementFixture{
		root:    filepath.Join(base, "home", "reports"),
		outside: filepath.Join(base, "secret"),
	}
	writeFile(t, filepath.Join(f.root, "ok.html"), "<title>ok</title>OK-REPORT", time.Time{})
	writeFile(t, filepath.Join(f.root, "sub dir", "한글 리포트.html"), "<title>k</title>KOREAN-REPORT", time.Time{})
	writeFile(t, filepath.Join(f.root, ".env"), secret, time.Time{})
	writeFile(t, filepath.Join(f.root, ".git", "config"), secret, time.Time{})
	writeFile(t, filepath.Join(f.outside, "passwd.html"), secret, time.Time{})
	writeFile(t, filepath.Join(f.outside, "id_rsa"), secret, time.Time{})
	writeFile(t, filepath.Join(base, "home", "notes.html"), secret, time.Time{})
	// Escaping symlinks inside the root: a file and a directory.
	must(t, os.Symlink(filepath.Join(f.outside, "id_rsa"), filepath.Join(f.root, "escape.html")))
	must(t, os.Symlink(f.outside, filepath.Join(f.root, "escdir")))
	must(t, os.Symlink("../../secret/id_rsa", filepath.Join(f.root, "relescape.html")))
	// A symlink that stays inside the root is fine.
	must(t, os.Symlink("ok.html", filepath.Join(f.root, "alias.html")))
	// A registered file outside every root, its sibling, and a registered
	// symlink that points out of its directory.
	regDir := filepath.Join(base, "proj", "out")
	f.registered = filepath.Join(regDir, "report.html")
	writeFile(t, f.registered, "<title>reg</title>REGISTERED-REPORT", time.Time{})
	writeFile(t, filepath.Join(regDir, "sibling.html"), secret, time.Time{})
	f.regLink = filepath.Join(regDir, "link.html")
	must(t, os.Symlink(filepath.Join(f.outside, "passwd.html"), f.regLink))
	return f
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestReportServerConfinement(t *testing.T) {
	f := newConfinementFixture(t)
	ix := NewIndex([]string{f.root})
	must(t, ix.Register(f.registered, "s1"))
	must(t, ix.Register(f.regLink, "s1"))
	s := NewServer(ix, 0)
	base := startServer(t, s)
	addr := s.ln.Addr().String()
	host := addr
	tok := "/" + s.token

	if !strings.HasPrefix(base, "http://127.0.0.1:") || !strings.HasSuffix(base, tok) || len(s.token) != 2*tokenBytes {
		t.Fatalf("base URL %q is not 127.0.0.1 with a capability token", base)
	}

	// The capability: no token, a wrong token, a token prefix or suffix
	// trick, or the token in another place is refused, even for a report.
	wrong := "/" + strings.Repeat("0", 2*tokenBytes)
	for _, target := range []string{
		f.root + "/ok.html",
		"/",
		wrong + f.root + "/ok.html",
		tok + "x" + f.root + "/ok.html",
		tok[:len(tok)-1] + f.root + "/ok.html",
		f.root + tok + "/ok.html",
		"/?t=" + s.token,
	} {
		if code, body := rawGet(t, addr, target, host); code != http.StatusForbidden || strings.Contains(body, "OK-REPORT") {
			t.Errorf("GET %q without the capability = %d, want 403", target, code)
		}
	}
	if la := s.ln.Addr().(*net.TCPAddr); !la.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("listening on %v, want 127.0.0.1 only", la)
	}

	allowed := map[string]string{
		f.root + "/ok.html":    "OK-REPORT",
		f.root + "/alias.html": "OK-REPORT",
		f.root + "/sub%20dir/%ED%95%9C%EA%B8%80%20%EB%A6%AC%ED%8F%AC%ED%8A%B8.html": "KOREAN-REPORT",
		f.registered: "REGISTERED-REPORT",
	}
	for target, want := range allowed {
		code, body := rawGet(t, addr, tok+target, host)
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("GET %q = %d %q, want 200 with %q", target, code, body, want)
		}
	}

	denied := []string{
		// Plain traversal and its encodings.
		f.root + "/../secret/id_rsa",
		f.root + "/../../secret/id_rsa",
		f.root + "/%2e%2e/%2e%2e/secret/id_rsa",
		f.root + "/%2E%2E%2F%2E%2E%2Fsecret%2Fid_rsa",
		f.root + "/..%2f..%2fsecret/id_rsa",
		f.root + "/sub%20dir/../../notes.html",
		f.root + "/./ok.html/../../notes.html",
		f.root + "/..",
		f.root + "/ok.html/..",
		f.root + "/ok.html%00.txt",
		f.root + "/..%5c..%5csecret%5cid_rsa",
		// Absolute paths outside every root, in every spelling.
		f.outside + "/id_rsa",
		f.outside + "/passwd.html",
		"/etc/passwd",
		"//etc/passwd",
		"/%2Fetc/passwd",
		"http://" + host + "/etc/passwd",
		"http://" + host + f.outside + "/id_rsa",
		filepath.Dir(f.root) + "/notes.html",
		// Symlinks escaping the root (file, relative, through a directory).
		f.root + "/escape.html",
		f.root + "/relescape.html",
		f.root + "/escdir/id_rsa",
		f.root + "/escdir/passwd.html",
		// Dotfiles inside a root.
		f.root + "/.env",
		f.root + "/.git/config",
		// A registered file grants only itself, not its directory, and a
		// registered symlink cannot leave its directory.
		filepath.Dir(f.registered) + "/sibling.html",
		f.regLink,
		// No listings: roots, their subdirectories, or anything outside.
		f.root,
		f.root + "/",
		f.root + "/sub%20dir",
		f.outside,
		filepath.Dir(f.registered),
		"/tmp",
		// Not an origin-form path at all.
		"*",
	}
	for _, target := range denied {
		code, body := rawGet(t, addr, tok+target, host)
		if code == http.StatusOK || strings.Contains(body, secret) {
			t.Errorf("GET %q = %d (body %q): escaped confinement", target, code, body)
		}
	}

	// DNS rebinding: a foreign Host header is refused even for a report.
	for _, h := range []string{"evil.example:" + strconv.Itoa(s.Port()), "127.0.0.1", "127.0.0.1:1"} {
		if code, _ := rawGet(t, addr, tok+f.root+"/ok.html", h); code != http.StatusForbidden {
			t.Errorf("Host %q: status %d, want 403", h, code)
		}
	}
	if code, _ := rawGet(t, addr, tok+f.root+"/ok.html", "localhost:"+strconv.Itoa(s.Port())); code != http.StatusOK {
		t.Errorf("Host localhost: status %d, want 200", code)
	}

	// Only GET/HEAD.
	req, _ := http.NewRequest(http.MethodPost, base+f.root+"/ok.html", strings.NewReader("x"))
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST status %d, want 405", resp.StatusCode)
	}

	// The index lists the reports but never the secrets.
	code, body := rawGet(t, addr, tok, host)
	if code != http.StatusOK || !strings.Contains(body, "ok.html") || !strings.Contains(body, tok+"/") || !strings.Contains(body, "report.html") {
		t.Errorf("index = %d %q", code, body)
	}
	if strings.Contains(body, "id_rsa") || strings.Contains(body, ".env") || strings.Contains(body, "sibling") {
		t.Errorf("index leaks files: %q", body)
	}

	// URLFor round-trips through the server and refuses foreign paths.
	u, ok := s.URLFor(filepath.Join(f.root, "sub dir", "한글 리포트.html"))
	if !ok {
		t.Fatal("URLFor of a report under a root failed")
	}
	resp, err = http.Get(u)
	must(t, err)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "KOREAN-REPORT") {
		t.Errorf("GET URLFor %q = %d", u, resp.StatusCode)
	}
	for _, p := range []string{f.outside + "/id_rsa", "relative.html", f.root + "/.env"} {
		if u, ok := s.URLFor(p); ok {
			t.Errorf("URLFor(%q) = %q, want refused", p, u)
		}
	}
}

func TestReportServerHeaders(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"a.html", "b.HTM", "s.css", "i.png", "d.svg", "x.unknown", "noext"} {
		writeFile(t, filepath.Join(root, n), "<script>alert(1)</script>", time.Time{})
	}
	s := NewServer(NewIndex([]string{root}), 0)
	base := startServer(t, s)
	for name, want := range map[string]string{
		"a.html":    "text/html; charset=utf-8",
		"b.HTM":     "text/html; charset=utf-8",
		"s.css":     "text/css; charset=utf-8",
		"i.png":     "image/png",
		"d.svg":     "image/svg+xml",
		"x.unknown": "application/octet-stream",
		"noext":     "application/octet-stream",
	} {
		resp, err := http.Get(base + root + "/" + name)
		must(t, err)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d", name, resp.StatusCode)
			continue
		}
		if got := resp.Header.Get("Content-Type"); got != want {
			t.Errorf("%s: Content-Type %q, want %q", name, got, want)
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", name)
		}
		if csp := resp.Header.Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox ") || strings.Contains(csp, "allow-same-origin") {
			t.Errorf("%s: CSP %q, want an opaque-origin sandbox", name, csp)
		}
	}
	// HEAD works and sends no body.
	resp, err := http.Head(base + root + "/a.html")
	must(t, err)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(b) != 0 {
		t.Errorf("HEAD = %d, %d body bytes", resp.StatusCode, len(b))
	}
}

func TestReportServerPortAndLifecycle(t *testing.T) {
	// Occupy a port; the server must take the next free one.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port
	if busyPort+PortTries > 65535 {
		t.Skipf("ephemeral port %d too close to the top of the range", busyPort)
	}

	s := NewServer(NewIndex(nil), busyPort)
	if s.Running() || s.URL() != "" || s.Port() != 0 {
		t.Fatal("new server reports running")
	}
	base, err := s.Start()
	must(t, err)
	port := s.Port()
	if port <= busyPort || port >= busyPort+PortTries {
		t.Errorf("port %d, want the next free one after busy %d", port, busyPort)
	}
	if base != "http://127.0.0.1:"+strconv.Itoa(port)+"/"+s.token || s.URL() != base {
		t.Errorf("base %q URL %q port %d", base, s.URL(), port)
	}
	again, err := s.Start()
	must(t, err)
	if again != base {
		t.Errorf("second Start = %q, want the running %q", again, base)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	must(t, s.Stop(ctx))
	must(t, s.Stop(ctx)) // idempotent
	if s.Running() || s.URL() != "" {
		t.Error("stopped server reports running")
	}
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second); err == nil {
		c.Close()
		t.Error("port still accepting after Stop")
	}
	if _, ok := s.URLFor("/x/y.html"); ok {
		t.Error("URLFor on a stopped server")
	}
	// A restart gets a fresh capability: old URLs stop working.
	oldTok := strings.TrimPrefix(base, "http://127.0.0.1:"+strconv.Itoa(port)+"/")
	restarted, err := s.Start()
	must(t, err)
	if strings.HasSuffix(restarted, "/"+oldTok) || s.token == "" {
		t.Errorf("restart reused the capability token: %q", restarted)
	}
	must(t, s.Stop(ctx))

	// Restart works (ephemeral port this time).
	s2 := NewServer(NewIndex(nil), 0)
	startServer(t, s2)
	if s2.Port() == 0 {
		t.Error("ephemeral start has no port")
	}

	// All ports in the range busy: a clear error, nothing left listening.
	var held []net.Listener
	defer func() {
		for _, l := range held {
			l.Close()
		}
	}()
	first := 0
	for range 50 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		must(t, err)
		p := l.Addr().(*net.TCPAddr).Port
		l.Close()
		if p+PortTries > 65535 {
			continue
		}
		ok := true
		var ls []net.Listener
		for q := p; q < p+PortTries; q++ {
			l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(q))
			if err != nil {
				ok = false
				break
			}
			ls = append(ls, l)
		}
		if ok {
			held, first = ls, p
			break
		}
		for _, l := range ls {
			l.Close()
		}
	}
	if first == 0 {
		t.Skip("could not reserve a block of ports")
	}
	s3 := NewServer(NewIndex(nil), first)
	if _, err := s3.Start(); err == nil || s3.Running() {
		_ = s3.Stop(ctx)
		t.Errorf("Start with %d-%d busy = %v, want an error", first, first+PortTries-1, err)
	}
}
