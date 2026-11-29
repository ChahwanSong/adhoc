package reports

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// writeFile creates p (and its parents) with content and mtime.
func writeFile(t *testing.T, p, content string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func paths(reps []Report) []string {
	var out []string
	for _, r := range reps {
		out = append(out, r.Path)
	}
	return out
}

func TestScanAndRegister(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	cfgDir := filepath.Join(home, "reports")
	cwd := filepath.Join(base, "proj")
	other := filepath.Join(base, "elsewhere")
	t0 := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

	writeFile(t, filepath.Join(cfgDir, "2026-11-30-a.html"),
		"<!doctype html><html><head><TITLE lang=ko>\n 배포 \x1b[31m결과 &amp; 요약\u202e </TITLE></head></html>", t0.Add(3*time.Hour))
	writeFile(t, filepath.Join(cfgDir, "sub", "b.htm"), "<html><body>no title</body></html>", t0.Add(1*time.Hour))
	writeFile(t, filepath.Join(cfgDir, "notes.txt"), "not a report", t0)
	writeFile(t, filepath.Join(cfgDir, ".hidden.html"), "<title>hidden</title>", t0)
	writeFile(t, filepath.Join(cfgDir, ".git", "x.html"), "<title>git</title>", t0)
	writeFile(t, filepath.Join(cfgDir, "a", "b", "c", "too-deep.html"), "<title>deep</title>", t0)
	writeFile(t, filepath.Join(cfgDir, "a", "b", "deep-ok.html"), "<title>ok</title>", t0.Add(-time.Hour))
	writeFile(t, filepath.Join(cwd, "reports", "c.html"), "<title>세션 리포트</title>", t0.Add(2*time.Hour))
	writeFile(t, filepath.Join(other, "out.html"), "<title>registered</title>", t0.Add(4*time.Hour))
	writeFile(t, filepath.Join(other, "sibling.html"), "<title>sibling</title>", t0.Add(5*time.Hour))
	// A symlink in a root is not followed by the scan.
	if err := os.Symlink(filepath.Join(other, "sibling.html"), filepath.Join(cfgDir, "link.html")); err != nil {
		t.Fatal(err)
	}
	// A FIFO named *.html must not hang the scan.
	if err := syscall.Mkfifo(filepath.Join(cfgDir, "fifo.html"), 0o644); err != nil {
		t.Fatal(err)
	}

	ix := NewIndex(ExpandDirs(nil, home))
	ix.SetSessionDirs(map[string]string{"s2": cwd, "bad": "relative/dir"})

	// Registration: absolute .html only.
	for _, bad := range []string{"rel/x.html", filepath.Join(other, "x.txt"), "", filepath.Join(other, "x\x00.html")} {
		if err := ix.Register(bad, "s1"); !errors.Is(err, ErrNotReport) {
			t.Errorf("Register(%q) = %v, want ErrNotReport", bad, err)
		}
	}
	if err := ix.Register(filepath.Join(other, ".", "out.html"), "s1"); err != nil {
		t.Fatal(err)
	}
	// Registering a file that is also under a root tags it with the writer.
	if err := ix.Register(filepath.Join(cwd, "reports", "c.html"), "s3"); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(other, "missing.html")
	if err := ix.Register(missing, "s1"); err != nil {
		t.Fatal(err)
	}

	roots := ix.Roots()
	wantRoots := []Root{{Dir: cfgDir}, {Dir: filepath.Join(cwd, "reports"), Session: "s2"}}
	if !slices.Equal(roots, wantRoots) {
		t.Fatalf("Roots = %+v, want %+v", roots, wantRoots)
	}

	done := make(chan []Report, 1)
	go func() { done <- ix.Scan() }()
	var reps []Report
	select {
	case reps = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Scan hung (FIFO opened blocking?)")
	}

	want := []string{
		filepath.Join(other, "out.html"),
		filepath.Join(cfgDir, "2026-11-30-a.html"),
		filepath.Join(cwd, "reports", "c.html"),
		filepath.Join(cfgDir, "sub", "b.htm"),
		filepath.Join(cfgDir, "a", "b", "deep-ok.html"),
	}
	if got := paths(reps); !slices.Equal(got, want) {
		t.Fatalf("Scan paths (newest first) =\n%q\nwant\n%q", got, want)
	}
	byPath := map[string]Report{}
	for _, r := range reps {
		byPath[r.Path] = r
	}
	a := byPath[filepath.Join(cfgDir, "2026-11-30-a.html")]
	if a.Title != "배포 [31m결과 & 요약" {
		t.Errorf("title = %q: want entities decoded, whitespace collapsed, ESC and bidi dropped", a.Title)
	}
	if a.Session != "" || a.Registered {
		t.Errorf("configured-dir report: session %q registered %v", a.Session, a.Registered)
	}
	if a.Size == 0 || !a.ModTime.Equal(t0.Add(3*time.Hour)) {
		t.Errorf("size %d mtime %v", a.Size, a.ModTime)
	}
	if b := byPath[filepath.Join(cfgDir, "sub", "b.htm")]; b.Title != "b" {
		t.Errorf("untitled report title = %q, want file name", b.Title)
	}
	if c := byPath[filepath.Join(cwd, "reports", "c.html")]; c.Session != "s3" || !c.Registered || c.Title != "세션 리포트" {
		t.Errorf("registered root report = %+v, want session s3 (the writer), registered", c)
	}
	if o := byPath[filepath.Join(other, "out.html")]; o.Session != "s1" || !o.Registered || o.Title != "registered" {
		t.Errorf("registered report = %+v", o)
	}

	// Missing registered files are forgotten; the rest stay.
	if got := ix.Registered(); slices.Contains(got, missing) || len(got) != 2 {
		t.Errorf("Registered after scan = %q, want missing.html pruned", got)
	}

	// A session dir is tagged with its session when not registered.
	ix.Unregister(filepath.Join(cwd, "reports", "c.html"))
	for _, r := range ix.Scan() {
		if r.Path == filepath.Join(cwd, "reports", "c.html") && (r.Session != "s2" || r.Registered) {
			t.Errorf("session-dir report = %+v, want session s2", r)
		}
	}
}

func TestRegisterEvictsOldest(t *testing.T) {
	ix := NewIndex(nil)
	for i := range MaxRegistered + 3 {
		if err := ix.Register(fmt.Sprintf("/r/f%d.html", i), "s"); err != nil {
			t.Fatal(err)
		}
	}
	got := ix.Registered()
	if len(got) != MaxRegistered {
		t.Fatalf("%d registered, want %d", len(got), MaxRegistered)
	}
	if slices.Contains(got, "/r/f0.html") || slices.Contains(got, "/r/f2.html") || !slices.Contains(got, "/r/f3.html") {
		t.Error("oldest registration was not evicted")
	}
}

func TestPathFromTool(t *testing.T) {
	for _, tc := range []struct {
		tool, file, cwd string
		want            string
		ok              bool
	}{
		{"Write", "/w/r/x.html", "/w", "/w/r/x.html", true},
		{"Edit", "r/../r/x.HTM", "/w", "/w/r/x.HTM", true},
		{"MultiEdit", "x.html", "/w", "/w/x.html", true},
		{"Write", "x.html", "", "", false},
		{"Write", "/w/x.md", "/w", "", false},
		{"Read", "/w/x.html", "/w", "", false},
		{"Bash", "/w/x.html", "/w", "", false},
		{"Write", "", "/w", "", false},
	} {
		got, ok := PathFromTool(tc.tool, tc.file, tc.cwd)
		if got != tc.want || ok != tc.ok {
			t.Errorf("PathFromTool(%q, %q, %q) = %q, %v; want %q, %v", tc.tool, tc.file, tc.cwd, got, ok, tc.want, tc.ok)
		}
	}
}

func TestExpandDirs(t *testing.T) {
	got := ExpandDirs([]string{"~/reports", "~", "/srv/r/", "rel", "", "/", "/srv/r", " ~/out "}, "/home/u")
	want := []string{"/home/u/reports", "/home/u", "/srv/r", "/home/u/out"}
	if !slices.Equal(got, want) {
		t.Errorf("ExpandDirs = %q, want %q", got, want)
	}
	if got := ExpandDirs(nil, "/home/u"); !slices.Equal(got, []string{"/home/u/reports"}) {
		t.Errorf("default dirs = %q", got)
	}
	if got := ExpandDirs([]string{"~/x"}, ""); len(got) != 0 {
		t.Errorf("~ without home = %q", got)
	}
}

func TestExtractTitle(t *testing.T) {
	for doc, want := range map[string]string{
		"<title>A</title>":                                       "A",
		"<titles>no</titles><title>B</title>":                    "B",
		"<title\n data-x=1>C &lt;D&gt;</title  >":                "C <D>",
		"<title>unterminated":                                    "",
		"<p>none</p>":                                            "",
		"<title>a\u2028b\tc\r\nd</title>":                        "a b c d",
		"<title>\u009b2J\xff\u200f\ufeffx</title>":               "2J\ufffdx",
		"<title>" + strings.Repeat("가", MaxTitle+5) + "</title>": strings.Repeat("가", MaxTitle-1) + "…",
	} {
		if got := ExtractTitle([]byte(doc)); got != want {
			t.Errorf("ExtractTitle(%q) = %q, want %q", doc, got, want)
		}
	}
}

// TestHTMLReportSkillAndReporter checks the plugin files this package's
// feature ships: the html-report skill and the reporter agent agree on
// the template rules and the default save location.
func TestHTMLReportSkillAndReporter(t *testing.T) {
	read := func(p string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "plugin", "files", p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	skill := read("skills/html-report/SKILL.md")
	header, body, ok := strings.Cut(strings.TrimPrefix(skill, "---\n"), "\n---\n")
	if !ok || !strings.HasPrefix(skill, "---\n") {
		t.Fatal("SKILL.md: no frontmatter")
	}
	fields := map[string]string{}
	for _, line := range strings.Split(header, "\n") {
		k, v, ok := strings.Cut(line, ": ")
		if !ok {
			t.Fatalf("SKILL.md: frontmatter line %q", line)
		}
		fields[k] = v
	}
	if fields["name"] != "html-report" {
		t.Errorf("name = %q", fields["name"])
	}
	if d := fields["description"]; len(d) < 60 || len(d) > 400 || !strings.Contains(d, "Use when") {
		t.Errorf("description %q: want 60-400 bytes saying when to use it", d)
	}
	if v, ok := fields["disable-model-invocation"]; ok && v != "false" {
		t.Errorf("disable-model-invocation = %q: the model must be able to load it", v)
	}
	common := []string{"self-contained", "inline CSS", "prefers-color-scheme", "Malgun Gothic", "Noto Sans KR",
		"@media print", "~/reports/<YYYY-MM-DD>-<slug>.html", "Summary", "Details", "Appendix"}
	for _, s := range append(common, "$ARGUMENTS", "word-break: keep-all") {
		if !strings.Contains(body, s) {
			t.Errorf("html-report SKILL.md lacks %q", s)
		}
	}
	_, tmpl, ok := strings.Cut(body, "```html\n")
	tmpl, _, closed := strings.Cut(tmpl, "\n```\n")
	if !ok || !closed {
		t.Fatal("html-report SKILL.md has no ```html template block")
	}
	for _, s := range []string{"<!doctype html>", "<title>", `<meta charset="utf-8">`, `name="viewport"`,
		"prefers-color-scheme: dark", "@media print", "Malgun Gothic", "Noto Sans KR", `id="summary"`, `id="details"`, `id="appendix"`} {
		if !strings.Contains(tmpl, s) {
			t.Errorf("html-report template lacks %q", s)
		}
	}
	for _, s := range []string{"http:", "https:", "<script", "<link", "@import", "url(", "<img", "<iframe"} {
		if strings.Contains(strings.ToLower(tmpl), s) {
			t.Errorf("html-report template is not self-contained: contains %q", s)
		}
	}
	// Summary comes before Details, Details before Appendix.
	if s, d, a := strings.Index(tmpl, `id="summary"`), strings.Index(tmpl, `id="details"`), strings.Index(tmpl, `id="appendix"`); !(s < d && d < a) {
		t.Errorf("template order summary %d, details %d, appendix %d", s, d, a)
	}
	reporter := read("agents/reporter.md")
	for _, s := range append(common, "adhoc:html-report") {
		if !strings.Contains(reporter, s) {
			t.Errorf("reporter.md lacks %q", s)
		}
	}
}
