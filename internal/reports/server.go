package reports

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"html"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultPort is the report server's preferred port ([reports] port).
	DefaultPort = 7337
	// PortTries is how many consecutive ports Start tries from the
	// configured one before giving up.
	PortTries = 20
	// StopGrace bounds how long Stop waits for in-flight requests.
	StopGrace = time.Second
	// listenHost is the only address the server binds.
	listenHost = "127.0.0.1"
	// sandboxCSP gives every served document an opaque origin: a report's
	// scripts (if any) cannot read other reports from the same server, and
	// no page can frame it.
	sandboxCSP = "sandbox allow-scripts allow-popups allow-modals allow-downloads; frame-ancestors 'none'"
	indexCSP   = "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'"
)

// contentTypes maps extensions to the Content-Type served; anything else
// is application/octet-stream (never sniffed).
var contentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".htm":   "text/html; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".json":  "application/json",
	".txt":   "text/plain; charset=utf-8",
	".md":    "text/plain; charset=utf-8",
	".log":   "text/plain; charset=utf-8",
	".csv":   "text/csv; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".gif":   "image/gif",
	".webp":  "image/webp",
	".ico":   "image/x-icon",
	".pdf":   "application/pdf",
	".woff":  "font/woff",
	".woff2": "font/woff2",
}

// ContentType returns the Content-Type the server sends for name.
func ContentType(name string) string {
	if ct, ok := contentTypes[strings.ToLower(filepath.Ext(name))]; ok {
		return ct
	}
	return "application/octet-stream"
}

// Server is the local static report server. It binds 127.0.0.1 only and
// serves nothing but files under the Index's roots and its registered
// files; see ServeHTTP for the confinement rules.
type Server struct {
	ix   *Index
	port int // preferred port; 0 = ephemeral

	mu   sync.Mutex
	srv  *http.Server
	ln   net.Listener
	done chan struct{}
	// token is a random capability generated at every Start: every URL
	// begins with /<token>/, and a request without it is refused. Binding
	// 127.0.0.1 alone does not stop other local users or processes (or,
	// on WSL, Windows processes through localhost forwarding) from reading
	// reports; only someone shown a URL by adhoc can.
	token string
}

// tokenBytes is the size of the capability token (128 bits).
const tokenBytes = 16

func newToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// NewServer returns a stopped server for ix that prefers port (0 picks an
// ephemeral port; a negative port means DefaultPort).
func NewServer(ix *Index, port int) *Server {
	if port < 0 || port > 65535 {
		port = DefaultPort
	}
	return &Server{ix: ix, port: port}
}

// Start binds 127.0.0.1 on the preferred port, or the next free one of
// PortTries, and serves in the background. It returns the base URL
// ("http://127.0.0.1:<port>/<token>", a fresh token per start); starting a
// running server returns its URL.
func (s *Server) Start() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return s.baseLocked(), nil
	}
	token, err := newToken()
	if err != nil {
		return "", fmt.Errorf("reports: token: %w", err)
	}
	ln, err := listen(s.port)
	if err != nil {
		return "", err
	}
	s.token = token
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	s.srv, s.ln, s.done = srv, ln, done
	return s.baseLocked(), nil
}

// listen binds the first free port of [port, port+PortTries).
func listen(port int) (net.Listener, error) {
	if port == 0 {
		return net.Listen("tcp", net.JoinHostPort(listenHost, "0"))
	}
	var firstErr error
	for p := port; p < port+PortTries && p <= 65535; p++ {
		ln, err := net.Listen("tcp", net.JoinHostPort(listenHost, strconv.Itoa(p)))
		if err == nil {
			return ln, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, fmt.Errorf("reports: no free port in %d-%d: %w", port, port+PortTries-1, firstErr)
}

// Stop shuts the server down: in-flight requests get up to StopGrace (or
// until ctx ends, if sooner) to finish, then every connection is closed.
// The port is free when Stop returns. Stopping a stopped server is a
// no-op.
func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	srv, done := s.srv, s.done
	s.srv, s.ln, s.done, s.token = nil, nil, nil, ""
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	// Shutdown alone can wait up to 5 s for a connection that never sent
	// a request (net/http counts it as active until then).
	ctx, cancel := context.WithTimeout(ctx, StopGrace)
	defer cancel()
	var err error
	if srv.Shutdown(ctx) != nil {
		err = srv.Close()
	}
	<-done
	return err
}

// Running reports whether the server is serving.
func (s *Server) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ln != nil
}

// URL returns the base URL, or "" when stopped.
func (s *Server) URL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.baseLocked()
}

// Port returns the bound port, or 0 when stopped.
func (s *Server) Port() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return 0
	}
	return s.ln.Addr().(*net.TCPAddr).Port
}

func (s *Server) baseLocked() string {
	return "http://" + s.ln.Addr().String() + "/" + s.token
}

// stripToken checks that request path p starts with the capability
// (/<token>, then "/" or the end) and returns the rest ("/" for the index).
// The comparison is constant-time.
func (s *Server) stripToken(p string) (string, bool) {
	s.mu.Lock()
	token := s.token
	s.mu.Unlock()
	if token == "" || len(p) < 1+len(token) || p[0] != '/' {
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(p[1:1+len(token)]), []byte(token)) != 1 {
		return "", false
	}
	rest := p[1+len(token):]
	switch {
	case rest == "":
		return "/", true
	case rest[0] == '/':
		return rest, true
	}
	return "", false // "/<token>x...": not this server's capability
}

// URLFor returns the URL that serves the report at the absolute path p;
// ok is false when the server is stopped or p is not servable.
func (s *Server) URLFor(p string) (string, bool) {
	base := s.URL()
	if base == "" || !filepath.IsAbs(p) {
		return "", false
	}
	p = filepath.Clean(p)
	if _, ok := s.ix.resolve(p); !ok {
		return "", false
	}
	return base + (&url.URL{Path: p}).EscapedPath(), true
}

// ServeHTTP serves GET/HEAD requests. The URL path is the file's absolute
// path. Confinement:
//   - the Host header must name the loopback listener (defeats DNS
//     rebinding from a web page);
//   - the decoded path must already be clean (no "..", ".", "//", trailing
//     slash, backslash or NUL), so encoded traversal like %2e%2e fails too;
//   - it must be a registered file (opened by name inside its directory) or
//     lie under a root with no dot component below the root;
//   - a root that is itself a symlink is resolved first (realDir): a
//     configured root follows its link, a session root only when the link
//     stays strictly below the session's cwd;
//   - the open goes through os.Root, which refuses symlinks that leave the
//     root; a registered file is never served through a symlink;
//   - only regular files are served; directories are never listed, except
//     "/", which lists the known reports.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.hostAllowed(r.Host) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	p, ok := s.stripToken(r.URL.Path)
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if p == "/" {
		s.serveIndex(w, r)
		return
	}
	if !validRequestPath(p) {
		http.NotFound(w, r)
		return
	}
	t, ok := s.ix.resolve(p)
	if !ok {
		http.NotFound(w, r)
		return
	}
	root, err := t.open()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	if t.registered {
		// A registered file is served only as itself, never through a
		// symlink (even one to a sibling in its directory).
		if li, err := root.Lstat(t.rel); err != nil || li.Mode()&fs.ModeSymlink != 0 {
			http.NotFound(w, r)
			return
		}
	}
	f, err := root.Open(t.rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	h.Set("Content-Type", ContentType(t.rel))
	h.Set("Content-Security-Policy", sandboxCSP)
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

// validRequestPath reports whether p is an absolute, already-clean path
// without backslashes or NUL.
func validRequestPath(p string) bool {
	return strings.HasPrefix(p, "/") && path.Clean(p) == p && !strings.ContainsAny(p, "\\\x00")
}

// tokenPrefix is "/<token>" (links in the index carry the capability).
func (s *Server) tokenPrefix() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return "/" + s.token
}

// hostAllowed accepts only Host 127.0.0.1:<port> or localhost:<port>.
func (s *Server) hostAllowed(host string) bool {
	h, port, err := net.SplitHostPort(host)
	if err != nil || port != strconv.Itoa(s.Port()) {
		return false
	}
	return h == listenHost || strings.EqualFold(h, "localhost")
}

// serveIndex lists the known reports, newest first.
func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	reps := s.ix.Scan()
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="ko"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width, initial-scale=1"><title>adhoc reports</title>` +
		`<style>:root{color-scheme:light dark}body{font-family:system-ui,-apple-system,"Segoe UI","Malgun Gothic","Apple SD Gothic Neo","Noto Sans KR",sans-serif;max-width:60rem;margin:2rem auto;padding:0 1rem;line-height:1.5}` +
		`li{margin:.4rem 0}small{opacity:.7}</style></head><body><h1>adhoc reports</h1>`)
	if len(reps) == 0 {
		b.WriteString("<p>No reports.</p>")
	} else {
		b.WriteString("<ul>")
		for _, rep := range reps {
			if _, ok := s.ix.resolve(rep.Path); !ok {
				continue
			}
			fmt.Fprintf(&b, `<li><a href="%s">%s</a> <small>%s · %s</small></li>`,
				html.EscapeString(s.tokenPrefix()+(&url.URL{Path: rep.Path}).EscapedPath()),
				html.EscapeString(rep.Title),
				html.EscapeString(Clean(rep.Path)),
				rep.ModTime.Format("2006-01-02 15:04"))
		}
		b.WriteString("</ul>")
	}
	b.WriteString("</body></html>")
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", indexCSP)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(b.String()))
}
