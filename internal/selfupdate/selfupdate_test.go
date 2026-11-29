package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testTag = "v0.9.0"
	oldBin  = "\x7fELF old adhoc v0.8.0\n"
	newBin  = "\x7fELF new adhoc v0.9.0\n"
)

type tarEntry struct {
	name string
	body string
	typ  byte
}

func makeArchive(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Mode: 0o755, Typeflag: typ, ModTime: time.Unix(1, 0)}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		} else if typ == tar.TypeSymlink {
			h.Linkname = e.body
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func assetName(tag string) string {
	return fmt.Sprintf("adhoc_%s_linux_%s.tar.gz", tag, runtime.GOARCH)
}

// fakeGitHub serves the releases API and the release assets over TLS.
type fakeGitHub struct {
	srv     *httptest.Server
	tag     string
	archive []byte
	sums    []byte
	// archiveHandler, when set, serves the archive download instead.
	archiveHandler http.HandlerFunc

	mu   sync.Mutex
	hits map[string]int
}

func newFakeGitHub(t *testing.T, tag string, archive []byte) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{tag: tag, archive: archive, hits: map[string]int{}}
	sum := sha256.Sum256(archive)
	f.sums = fmt.Appendf(nil, "%x  %s\n%x  adhoc_%s_linux_other.tar.gz\n", sum, assetName(tag), sha256.Sum256(nil), tag)
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitHub) hit(p string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[p]
}

func (f *fakeGitHub) downloads() int {
	return f.hit("/dl/"+assetName(f.tag)) + f.hit("/dl/checksums.txt")
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits[r.URL.Path]++
	f.mu.Unlock()
	if r.Header.Get("User-Agent") == "" {
		http.Error(w, "no user agent", http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/repos/ChahwanSong/adhoc/releases/latest", "/repos/ChahwanSong/adhoc/releases/tags/" + f.tag:
		rel := map[string]any{
			"tag_name": f.tag,
			"html_url": "https://github.com/ChahwanSong/adhoc/releases/tag/" + f.tag,
			"assets": []map[string]any{
				{"name": "checksums.txt", "browser_download_url": f.srv.URL + "/dl/checksums.txt", "size": len(f.sums)},
				{"name": assetName(f.tag), "browser_download_url": f.srv.URL + "/dl/" + assetName(f.tag), "size": len(f.archive)},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(rel)
	case "/dl/checksums.txt":
		w.Write(f.sums)
	case "/dl/" + assetName(f.tag):
		if f.archiveHandler != nil {
			f.archiveHandler(w, r)
			return
		}
		w.Write(f.archive)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGitHub) opts(target string) Options {
	return Options{
		Current: "v0.8.0",
		Target:  target,
		APIBase: f.srv.URL,
		Client:  f.srv.Client(),
		Timeout: 10 * time.Second,
	}
}

// writeTarget writes the "installed" binary into a fresh temp dir.
func writeTarget(t *testing.T, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "adhoc")
	if err := os.WriteFile(p, []byte(oldBin), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// assertUntouched checks that target still holds the old binary with its
// mode and that no temp file was left next to it.
func assertUntouched(t *testing.T, target string, mode os.FileMode) {
	t.Helper()
	b, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != oldBin {
		t.Fatalf("target content changed: %q", b)
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != mode {
		t.Fatalf("target mode = %v, want %v", fi.Mode().Perm(), mode)
	}
	if names := dirNames(t, filepath.Dir(target)); len(names) != 1 || names[0] != "adhoc" {
		t.Fatalf("leftover files next to target: %v", names)
	}
}

func goodArchive(t *testing.T) []byte {
	return makeArchive(t,
		tarEntry{name: "README.md", body: "# adhoc"},
		tarEntry{name: "bin/adhoc", body: "\x7fELF decoy in a subdirectory"},
		tarEntry{name: "./adhoc", body: newBin},
		tarEntry{name: "adhoc", body: "\x7fELF second copy is ignored"},
	)
}

func TestSelfUpdateHappyPath(t *testing.T) {
	t.Run("latest replaces target keeping mode", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, goodArchive(t))
		target := writeTarget(t, 0o751)
		res, err := Run(context.Background(), gh.opts(target))
		if err != nil {
			t.Fatal(err)
		}
		want := Result{
			Current: "v0.8.0", Latest: testTag, UpdateAvailable: true, Updated: true,
			Path: target, Asset: assetName(testTag),
			ReleaseURL: "https://github.com/ChahwanSong/adhoc/releases/tag/v0.9.0",
		}
		if res != want {
			t.Fatalf("result = %+v\nwant %+v", res, want)
		}
		b, _ := os.ReadFile(target)
		if string(b) != newBin {
			t.Fatalf("target = %q", b)
		}
		fi, _ := os.Stat(target)
		if fi.Mode().Perm() != 0o751 {
			t.Fatalf("mode = %v", fi.Mode().Perm())
		}
		if names := dirNames(t, filepath.Dir(target)); len(names) != 1 {
			t.Fatalf("leftover files: %v", names)
		}
	})

	t.Run("symlink into a user dir updates the real file", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, goodArchive(t))
		real := writeTarget(t, 0o755)
		link := filepath.Join(t.TempDir(), "adhoc")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		res, err := Run(context.Background(), gh.opts(link))
		if err != nil {
			t.Fatal(err)
		}
		if !res.Updated || res.Path != real {
			t.Fatalf("result = %+v", res)
		}
		li, err := os.Lstat(link)
		if err != nil || li.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink replaced: %v %v", li, err)
		}
		if b, _ := os.ReadFile(link); string(b) != newBin {
			t.Fatalf("content via link = %q", b)
		}
	})

	t.Run("check only reports", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, goodArchive(t))
		target := writeTarget(t, 0o755)
		o := gh.opts(target)
		o.Check = true
		res, err := Run(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		if !res.UpdateAvailable || res.Updated || res.Latest != testTag || res.Blocked != "" {
			t.Fatalf("result = %+v", res)
		}
		if n := gh.downloads(); n != 0 {
			t.Fatalf("check downloaded %d assets", n)
		}
		assertUntouched(t, target, 0o755)
	})

	t.Run("up to date and newer local build", func(t *testing.T) {
		for _, cur := range []string{"v0.9.0", "0.9.0", "v0.9.0-2-gabc1234-dirty", "v0.10.0"} {
			gh := newFakeGitHub(t, testTag, goodArchive(t))
			target := writeTarget(t, 0o755)
			o := gh.opts(target)
			o.Current = cur
			res, err := Run(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if res.UpdateAvailable || res.Updated || gh.downloads() != 0 {
				t.Fatalf("current %s: result = %+v, downloads %d", cur, res, gh.downloads())
			}
			assertUntouched(t, target, 0o755)
		}
	})

	t.Run("older local builds update", func(t *testing.T) {
		for _, cur := range []string{"v0.9.0-rc.1", "v0.8.9-5-gdeadbee", "dev", ""} {
			gh := newFakeGitHub(t, testTag, goodArchive(t))
			target := writeTarget(t, 0o755)
			o := gh.opts(target)
			o.Current = cur
			res, err := Run(context.Background(), o)
			if err != nil || !res.Updated {
				t.Fatalf("current %q: result = %+v, err %v", cur, res, err)
			}
		}
	})

	t.Run("explicit version allows downgrade", func(t *testing.T) {
		gh := newFakeGitHub(t, "v0.8.1", makeArchive(t, tarEntry{name: "adhoc", body: newBin}))
		target := writeTarget(t, 0o700)
		o := gh.opts(target)
		o.Current = "v0.9.0"
		o.Version = "0.8.1"
		res, err := Run(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Updated || res.Latest != "v0.8.1" {
			t.Fatalf("result = %+v", res)
		}
		if gh.hit("/repos/ChahwanSong/adhoc/releases/tags/v0.8.1") != 1 || gh.hit("/repos/ChahwanSong/adhoc/releases/latest") != 0 {
			t.Fatalf("wrong API endpoint: %v", gh.hits)
		}
	})

	t.Run("missing version", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, goodArchive(t))
		target := writeTarget(t, 0o755)
		o := gh.opts(target)
		o.Version = "v0.7.7"
		if _, err := Run(context.Background(), o); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("err = %v", err)
		}
		assertUntouched(t, target, 0o755)
	})
}

func TestSelfUpdateChecksumMismatch(t *testing.T) {
	t.Run("archive hash differs", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, goodArchive(t))
		gh.sums = fmt.Appendf(nil, "%x  %s\n", sha256.Sum256([]byte("something else")), assetName(testTag))
		target := writeTarget(t, 0o755)
		res, err := Run(context.Background(), gh.opts(target))
		if !errors.Is(err, ErrChecksumMismatch) {
			t.Fatalf("err = %v", err)
		}
		if res.Updated {
			t.Fatal("Updated = true")
		}
		assertUntouched(t, target, 0o755)
	})

	t.Run("tampered archive served", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, goodArchive(t))
		evil := makeArchive(t, tarEntry{name: "adhoc", body: "\x7fELF evil"})
		gh.archiveHandler = func(w http.ResponseWriter, _ *http.Request) { w.Write(evil) }
		target := writeTarget(t, 0o755)
		if _, err := Run(context.Background(), gh.opts(target)); !errors.Is(err, ErrChecksumMismatch) {
			t.Fatalf("err = %v", err)
		}
		assertUntouched(t, target, 0o755)
	})

	t.Run("asset not listed or malformed", func(t *testing.T) {
		for _, sums := range []string{
			"",
			"0123  " + assetName(testTag) + "\n",
			strings.Repeat("ab", 32) + "  adhoc_v0.9.0_linux_other.tar.gz\n",
		} {
			gh := newFakeGitHub(t, testTag, goodArchive(t))
			gh.sums = []byte(sums)
			target := writeTarget(t, 0o755)
			if _, err := Run(context.Background(), gh.opts(target)); err == nil {
				t.Fatalf("sums %q: no error", sums)
			}
			if gh.hit("/dl/"+assetName(testTag)) != 0 {
				t.Fatalf("sums %q: archive downloaded without a checksum", sums)
			}
			assertUntouched(t, target, 0o755)
		}
	})

	t.Run("verified but unusable archives", func(t *testing.T) {
		for name, archive := range map[string][]byte{
			"no adhoc":      makeArchive(t, tarEntry{name: "README.md", body: "x"}, tarEntry{name: "sub/adhoc", body: newBin}),
			"not elf":       makeArchive(t, tarEntry{name: "adhoc", body: "#!/bin/sh\necho pwned\n"}),
			"symlink adhoc": makeArchive(t, tarEntry{name: "adhoc", body: "/bin/sh", typ: tar.TypeSymlink}),
			"empty adhoc":   makeArchive(t, tarEntry{name: "adhoc", body: ""}),
			"not gzip":      []byte("plain bytes"),
		} {
			gh := newFakeGitHub(t, testTag, archive)
			target := writeTarget(t, 0o755)
			if _, err := Run(context.Background(), gh.opts(target)); err == nil {
				t.Fatalf("%s: no error", name)
			}
			assertUntouched(t, target, 0o755)
		}
	})

	t.Run("binary over size limit", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, makeArchive(t, tarEntry{name: "adhoc", body: "\x7fELF" + strings.Repeat("x", 4096)}))
		target := writeTarget(t, 0o755)
		o := gh.opts(target)
		o.MaxBinarySize = 1024
		if _, err := Run(context.Background(), o); err == nil || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("err = %v", err)
		}
		assertUntouched(t, target, 0o755)
	})
}

func TestSelfUpdateNotWritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks do not apply to root")
	}

	t.Run("read-only directory", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, goodArchive(t))
		target := writeTarget(t, 0o755)
		dir := filepath.Dir(target)
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o755) })
		_, err := Run(context.Background(), gh.opts(target))
		if !errors.Is(err, ErrNotWritable) {
			t.Fatalf("err = %v", err)
		}
		if gh.downloads() != 0 {
			t.Fatal("downloaded before checking the target")
		}
		assertUntouched(t, target, 0o755)

		// --check reports the problem without failing.
		o := gh.opts(target)
		o.Check = true
		res, err := Run(context.Background(), o)
		if err != nil || !res.UpdateAvailable || !strings.Contains(res.Blocked, "not user-writable") {
			t.Fatalf("check: res = %+v, err = %v", res, err)
		}
	})

	t.Run("read-only binary", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, goodArchive(t))
		target := writeTarget(t, 0o555)
		if _, err := Run(context.Background(), gh.opts(target)); !errors.Is(err, ErrNotWritable) {
			t.Fatalf("err = %v", err)
		}
		assertUntouched(t, target, 0o555)
	})

	t.Run("symlink into a system dir", func(t *testing.T) {
		const sysBin = "/usr/bin/env"
		if _, err := os.Stat(filepath.Dir(sysBin)); err != nil {
			t.Skip("no /usr/bin")
		}
		if fi, err := os.Stat(sysBin); err != nil || !fi.Mode().IsRegular() {
			t.Skip("no regular /usr/bin/env")
		}
		before, _ := os.ReadFile(sysBin)
		gh := newFakeGitHub(t, testTag, goodArchive(t))
		// Belt and braces: even if the target check failed, the checksum
		// would not match and nothing could be written.
		gh.sums = []byte(strings.Repeat("00", 32) + "  " + assetName(testTag) + "\n")
		link := filepath.Join(t.TempDir(), "adhoc")
		if err := os.Symlink(sysBin, link); err != nil {
			t.Fatal(err)
		}
		_, err := Run(context.Background(), gh.opts(link))
		if !errors.Is(err, ErrNotWritable) || !strings.Contains(err.Error(), "do not own") {
			t.Fatalf("err = %v", err)
		}
		if gh.downloads() != 0 {
			t.Fatal("downloaded before refusing")
		}
		after, _ := os.ReadFile(sysBin)
		if !bytes.Equal(before, after) {
			t.Fatal("system binary changed")
		}
	})
}

func TestSelfUpdateInterrupted(t *testing.T) {
	archive := goodArchive(t)

	t.Run("connection dropped mid-body", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, archive)
		gh.archiveHandler = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(len(archive)))
			w.WriteHeader(http.StatusOK)
			w.Write(archive[:len(archive)/2])
			w.(http.Flusher).Flush()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}
		target := writeTarget(t, 0o755)
		res, err := Run(context.Background(), gh.opts(target))
		if err == nil || res.Updated || !strings.Contains(err.Error(), "interrupted") {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		assertUntouched(t, target, 0o755)
	})

	t.Run("stalled download times out", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, archive)
		stop := make(chan struct{})
		t.Cleanup(func() { close(stop) }) // runs before the server closes
		gh.archiveHandler = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(len(archive)))
			w.WriteHeader(http.StatusOK)
			w.Write(archive[:10])
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-stop:
			}
		}
		target := writeTarget(t, 0o755)
		o := gh.opts(target)
		o.Timeout = 300 * time.Millisecond
		start := time.Now()
		if _, err := Run(context.Background(), o); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
		if el := time.Since(start); el > 5*time.Second {
			t.Fatalf("took %v", el)
		}
		assertUntouched(t, target, 0o755)
	})

	t.Run("server error", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, archive)
		gh.archiveHandler = func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "\x1b[31mboom", http.StatusBadGateway)
		}
		target := writeTarget(t, 0o755)
		_, err := Run(context.Background(), gh.opts(target))
		if err == nil || !strings.Contains(err.Error(), "502") || strings.Contains(err.Error(), "\x1b") {
			t.Fatalf("err = %v", err)
		}
		assertUntouched(t, target, 0o755)
	})

	t.Run("oversized download", func(t *testing.T) {
		gh := newFakeGitHub(t, testTag, archive)
		big := bytes.Repeat([]byte{0}, 64<<10)
		gh.archiveHandler = func(w http.ResponseWriter, _ *http.Request) {
			// No Content-Length: the limit must hold on the stream itself.
			for range 4 {
				w.Write(big)
				w.(http.Flusher).Flush()
			}
		}
		target := writeTarget(t, 0o755)
		o := gh.opts(target)
		o.MaxArchiveSize = 100 << 10
		_, err := Run(context.Background(), o)
		if err == nil || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("err = %v", err)
		}
		assertUntouched(t, target, 0o755)
	})
}

func TestSelfUpdateRejectsInsecure(t *testing.T) {
	target := writeTarget(t, 0o755)
	if _, err := Run(context.Background(), Options{APIBase: "http://127.0.0.1:1", Target: target}); err == nil {
		t.Fatal("http API base accepted")
	}
	for _, o := range []Options{{Repo: "a/b/c"}, {Arch: "386"}, {Version: "latest"}, {Version: "v1.2"}, {Version: "v1.0.0+evil"}} {
		o.Target = target
		o.APIBase = "https://127.0.0.1:1" // never the internet, even on a bug
		if _, err := Run(context.Background(), o); err == nil {
			t.Fatalf("options %+v accepted", o)
		}
	}

	// Asset URLs must be https even when the API is.
	gh := newFakeGitHub(t, testTag, goodArchive(t))
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(gh.archive)
	}))
	defer plain.Close()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"tag_name": testTag,
			"assets": []map[string]any{
				{"name": "checksums.txt", "browser_download_url": plain.URL + "/checksums.txt"},
				{"name": assetName(testTag), "browser_download_url": plain.URL + "/a.tar.gz"},
			},
		})
	}))
	defer api.Close()
	_, err := Run(context.Background(), Options{Current: "v0.8.0", Target: target, APIBase: api.URL, Client: api.Client()})
	if err == nil || !strings.Contains(err.Error(), "non-https") {
		t.Fatalf("err = %v", err)
	}
	assertUntouched(t, target, 0o755)
}

func TestCompareVersions(t *testing.T) {
	ordered := []string{
		"v0.1.0", "v0.8.0-alpha", "v0.8.0-alpha.1", "v0.8.0-alpha.beta", "v0.8.0-beta.2",
		"v0.8.0-beta.11", "v0.8.0-rc.1", "v0.8.0", "v0.8.0-3-gabc1234", "v0.8.1", "v0.9.0", "v0.10.0", "v1.0.0",
	}
	for i := range ordered {
		for j := range ordered {
			got, err := CompareVersions(ordered[i], ordered[j])
			if err != nil {
				t.Fatal(err)
			}
			if want := sign(i - j); got != want {
				t.Errorf("Compare(%s, %s) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
	if c, _ := CompareVersions("0.9.0", "v0.9.0+build.5"); c != 0 {
		t.Errorf("build metadata affects precedence: %d", c)
	}
	if c, _ := CompareVersions("v0.9.0-dirty", "v0.9.0"); c != 1 {
		t.Errorf("dirty build: %d", c)
	}
	for _, bad := range []string{"", "dev", "v1", "v1.2", "v01.2.3", "v1.2.3-", "v1.2.3-a..b", "1.2.3.4", "v1.2.3 junk"} {
		if _, err := ParseVersion(bad); err == nil {
			t.Errorf("ParseVersion(%q) succeeded", bad)
		}
	}
}
