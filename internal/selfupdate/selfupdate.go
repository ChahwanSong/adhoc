// Package selfupdate replaces the running adhoc binary with a release
// from GitHub (`adhoc self-update [--check] [--version vX.Y.Z]`, spec §9).
//
// Safety properties:
//   - the archive is verified against the release's checksums.txt (SHA-256)
//     before anything is extracted;
//   - only the "adhoc" regular file is extracted, size-limited, and it must
//     be an ELF executable;
//   - the new binary is written to a temp file in the target's directory
//     and renamed over the target (atomic on one filesystem; a running
//     adhoc keeps its old inode), keeping the target's permission bits;
//   - any failure (network drop, timeout, checksum mismatch, bad archive)
//     removes the temp file and leaves the target untouched;
//   - a target that is not user-writable, or a symlink into a directory the
//     user does not own, is refused before anything is downloaded;
//   - all downloads go over https, size-limited and under one deadline.
package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
)

const (
	// DefaultRepo is the GitHub repository releases come from.
	DefaultRepo = "ChahwanSong/adhoc"
	// DefaultAPIBase is the GitHub REST API root.
	DefaultAPIBase = "https://api.github.com"
	// DefaultTimeout bounds the whole update (API calls and downloads).
	DefaultTimeout = 5 * time.Minute
	// DefaultMaxArchiveSize caps the downloaded .tar.gz.
	DefaultMaxArchiveSize = 64 << 20
	// DefaultMaxBinarySize caps the extracted binary.
	DefaultMaxBinarySize = 128 << 20

	maxReleaseJSON  = 2 << 20
	maxChecksumsTxt = 64 << 10
	maxTarEntries   = 64
	checksumsAsset  = "checksums.txt"
	binaryName      = "adhoc"
	userAgent       = "adhoc-self-update"
)

// Errors callers can test with errors.Is.
var (
	ErrNotWritable      = errors.New("binary is not user-writable")
	ErrChecksumMismatch = errors.New("checksum mismatch")
	ErrNoAsset          = errors.New("release has no matching asset")
)

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// Options configures Run. Zero values select the defaults.
type Options struct {
	Current string // running version (main.version); "dev" or "" = unknown
	Version string // release tag to install; "" = latest release
	Check   bool   // only report, never download or replace
	Target  string // binary to replace; "" = DefaultTarget()

	Repo           string       // "owner/name"; DefaultRepo
	APIBase        string       // https URL; DefaultAPIBase
	Arch           string       // GOARCH of the asset; runtime.GOARCH
	Client         *http.Client // nil = a client honouring proxy env vars
	Timeout        time.Duration
	MaxArchiveSize int64
	MaxBinarySize  int64
}

// Result describes what Run found and did.
type Result struct {
	Current         string // running version as given
	Latest          string // tag of the selected release
	UpdateAvailable bool   // the selected release differs from (latest: is newer than) Current
	Updated         bool   // the binary was replaced
	Path            string // file that was (or would be) replaced, symlinks resolved
	Blocked         string // why Path cannot be replaced (reported by --check); "" if it can
	Asset           string // archive name
	ReleaseURL      string // changelog link
}

// release is the subset of the GitHub release JSON adhoc reads.
type release struct {
	TagName string `json:"tag_name"`
	Draft   bool   `json:"draft"`
	Assets  []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

// Run checks for (and unless opts.Check installs) a release.
func Run(ctx context.Context, opts Options) (Result, error) {
	if err := opts.normalize(); err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	client := httpsOnly(opts.Client)

	res := Result{Current: opts.Current}
	rel, err := fetchRelease(ctx, client, opts)
	if err != nil {
		return res, err
	}
	latest, err := ParseVersion(rel.TagName)
	if err != nil || latest.Dev || rel.Draft || strings.Contains(rel.TagName, "+") {
		return res, fmt.Errorf("release tag %q is not a valid version", clean(rel.TagName))
	}
	if opts.Version != "" && rel.TagName != opts.Version {
		return res, fmt.Errorf("asked for release %s, got %q", opts.Version, clean(rel.TagName))
	}
	res.Latest = rel.TagName
	res.ReleaseURL = "https://github.com/" + opts.Repo + "/releases/tag/" + url.PathEscape(rel.TagName)
	res.Asset = fmt.Sprintf("%s_%s_linux_%s.tar.gz", binaryName, rel.TagName, opts.Arch)

	if cur, err := ParseVersion(opts.Current); err != nil {
		res.UpdateAvailable = true // unknown (dev) build: any release is an update
	} else if opts.Version == "" {
		res.UpdateAvailable = latest.Compare(cur) > 0
	} else {
		res.UpdateAvailable = latest.Compare(cur) != 0
	}

	var archiveURL, sumsURL string
	var archiveSize int64
	for _, a := range rel.Assets {
		switch a.Name {
		case res.Asset:
			archiveURL, archiveSize = a.URL, a.Size
		case checksumsAsset:
			sumsURL = a.URL
		}
	}
	if archiveURL == "" {
		return res, fmt.Errorf("%w: %s", ErrNoAsset, res.Asset)
	}
	if sumsURL == "" {
		return res, fmt.Errorf("%w: %s", ErrNoAsset, checksumsAsset)
	}
	if archiveSize > opts.MaxArchiveSize {
		return res, fmt.Errorf("%s is %d bytes, over the %d byte limit", res.Asset, archiveSize, opts.MaxArchiveSize)
	}

	realPath, mode, err := checkTarget(opts.Target)
	res.Path = realPath
	if err != nil {
		res.Blocked = err.Error()
	}
	if opts.Check || !res.UpdateAvailable {
		// --check reports whether the target could be replaced, without
		// failing the check itself.
		return res, nil
	}
	if err != nil {
		return res, err
	}

	sums, err := download(ctx, client, sumsURL, maxChecksumsTxt)
	if err != nil {
		return res, fmt.Errorf("download %s: %w", checksumsAsset, err)
	}
	want, err := lookupChecksum(sums, res.Asset)
	if err != nil {
		return res, err
	}
	archive, err := download(ctx, client, archiveURL, opts.MaxArchiveSize)
	if err != nil {
		return res, fmt.Errorf("download %s: %w", res.Asset, err)
	}
	if got := sha256.Sum256(archive); !bytes.Equal(got[:], want) {
		return res, fmt.Errorf("%w for %s (want %x, got %x)", ErrChecksumMismatch, res.Asset, want, got)
	}
	if err := install(archive, realPath, mode, opts.MaxBinarySize); err != nil {
		return res, err
	}
	res.Updated = true
	return res, nil
}

func (o *Options) normalize() error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("self-update supports linux only, not %s", runtime.GOOS)
	}
	if o.Repo == "" {
		o.Repo = DefaultRepo
	}
	if !repoRe.MatchString(o.Repo) {
		return fmt.Errorf("invalid repository %q", o.Repo)
	}
	if o.APIBase == "" {
		o.APIBase = DefaultAPIBase
	}
	o.APIBase = strings.TrimRight(o.APIBase, "/")
	if u, err := url.Parse(o.APIBase); err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("API base must be an https URL: %q", o.APIBase)
	}
	if o.Arch == "" {
		o.Arch = runtime.GOARCH
	}
	if o.Arch != "amd64" && o.Arch != "arm64" {
		return fmt.Errorf("unsupported architecture %q (releases exist for amd64 and arm64)", o.Arch)
	}
	if o.Version != "" {
		v := strings.TrimSpace(o.Version)
		if !strings.HasPrefix(v, "v") {
			v = "v" + v
		}
		pv, err := ParseVersion(v)
		if err != nil || pv.Dev || strings.ContainsAny(v, "+") {
			return fmt.Errorf("invalid --version %q (want vX.Y.Z)", o.Version)
		}
		o.Version = v
	}
	if o.Target == "" {
		t, err := DefaultTarget()
		if err != nil {
			return err
		}
		o.Target = t
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.MaxArchiveSize <= 0 {
		o.MaxArchiveSize = DefaultMaxArchiveSize
	}
	if o.MaxBinarySize <= 0 {
		o.MaxBinarySize = DefaultMaxBinarySize
	}
	return nil
}

// DefaultTarget returns the path of the running binary as the user
// invoked it (so a symlink such as ~/.local/bin/adhoc is seen as one), or
// os.Executable() when that path does not lead to the running file.
func DefaultTarget() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate running binary: %w", err)
	}
	if len(os.Args) == 0 || os.Args[0] == "" {
		return exe, nil
	}
	invoked := os.Args[0]
	if !strings.Contains(invoked, "/") {
		p, err := exec.LookPath(invoked)
		if err != nil {
			return exe, nil
		}
		invoked = p
	}
	invoked, err = filepath.Abs(invoked)
	if err != nil {
		return exe, nil
	}
	a, err1 := os.Stat(invoked)
	b, err2 := os.Stat(exe)
	if err1 == nil && err2 == nil && os.SameFile(a, b) {
		return invoked, nil
	}
	return exe, nil
}

// checkTarget resolves target and verifies it may be replaced: a regular
// file the user can write, in a directory the user can write; a symlink
// must point into a directory owned by the user. It returns the resolved
// path and the permission bits to keep.
func checkTarget(target string) (string, fs.FileMode, error) {
	abs, err := filepath.Abs(target)
	if err != nil {
		return target, 0, err
	}
	li, err := os.Lstat(abs)
	if err != nil {
		return abs, 0, fmt.Errorf("target binary: %w", err)
	}
	real := abs
	if li.Mode()&fs.ModeSymlink != 0 {
		real, err = filepath.EvalSymlinks(abs)
		if err != nil {
			return abs, 0, fmt.Errorf("target binary: %w", err)
		}
		dir := filepath.Dir(real)
		di, err := os.Stat(dir)
		if err != nil {
			return real, 0, fmt.Errorf("target directory: %w", err)
		}
		if st, ok := di.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
			return real, 0, fmt.Errorf("%w: %s is a symlink to %s, a directory you do not own (update it with your package manager)",
				ErrNotWritable, abs, dir)
		}
	}
	fi, err := os.Stat(real)
	if err != nil {
		return real, 0, fmt.Errorf("target binary: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return real, 0, fmt.Errorf("target %s is not a regular file", real)
	}
	const wOK = 2
	if syscall.Access(real, wOK) != nil {
		return real, 0, fmt.Errorf("%w: %s", ErrNotWritable, real)
	}
	if syscall.Access(filepath.Dir(real), wOK) != nil {
		return real, 0, fmt.Errorf("%w: directory %s is not writable", ErrNotWritable, filepath.Dir(real))
	}
	return real, fi.Mode().Perm(), nil
}

// httpsOnly returns a copy of c (or a default client) whose redirects
// must stay on https.
func httpsOnly(c *http.Client) *http.Client {
	var out http.Client
	if c != nil {
		out = *c
	} else {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.ResponseHeaderTimeout = 30 * time.Second
		out.Transport = tr
	}
	prev := out.CheckRedirect
	out.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return fmt.Errorf("refusing redirect to non-https URL %s", req.URL.Redacted())
		}
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
	return &out
}

func fetchRelease(ctx context.Context, client *http.Client, opts Options) (release, error) {
	u := opts.APIBase + "/repos/" + opts.Repo + "/releases/latest"
	what := "latest release"
	if opts.Version != "" {
		u = opts.APIBase + "/repos/" + opts.Repo + "/releases/tags/" + url.PathEscape(opts.Version)
		what = "release " + opts.Version
	}
	body, err := get(ctx, client, u, "application/vnd.github+json", maxReleaseJSON)
	if err != nil {
		var se *statusError
		if errors.As(err, &se) && se.code == http.StatusNotFound {
			return release{}, fmt.Errorf("%s of %s not found", what, opts.Repo)
		}
		return release{}, fmt.Errorf("query %s: %w", what, err)
	}
	var rel release
	if err := json.Unmarshal(body, &rel); err != nil {
		return release{}, fmt.Errorf("parse %s: %w", what, err)
	}
	return rel, nil
}

type statusError struct {
	code   int
	status string
}

func (e *statusError) Error() string { return "HTTP " + clean(e.status) }

// download fetches an asset URL, which must be https.
func download(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("refusing non-https download URL %q", clean(rawURL))
	}
	return get(ctx, client, u.String(), "application/octet-stream", limit)
}

// get performs one GET and returns at most limit bytes of body; a longer
// body, a non-200 status or a truncated transfer is an error.
func get(ctx context.Context, client *http.Client, u, accept string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &statusError{code: resp.StatusCode, status: resp.Status}
	}
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("response of %d bytes exceeds the %d byte limit", resp.ContentLength, limit)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("transfer interrupted: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response exceeds the %d byte limit", limit)
	}
	if resp.ContentLength >= 0 && int64(len(body)) != resp.ContentLength {
		return nil, fmt.Errorf("transfer interrupted: got %d of %d bytes", len(body), resp.ContentLength)
	}
	return body, nil
}

// lookupChecksum finds asset in a sha256sum-format checksums file.
func lookupChecksum(sums []byte, asset string) ([]byte, error) {
	for _, line := range strings.Split(string(sums), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || strings.TrimPrefix(f[1], "*") != asset {
			continue
		}
		sum, err := hex.DecodeString(f[0])
		if err != nil || len(sum) != sha256.Size {
			return nil, fmt.Errorf("malformed checksum for %s in %s", asset, checksumsAsset)
		}
		return sum, nil
	}
	return nil, fmt.Errorf("%s is not listed in %s", asset, checksumsAsset)
}

// install extracts the adhoc binary from the verified archive into a temp
// file next to dst and renames it over dst.
func install(archive []byte, dst string, mode fs.FileMode, maxBinary int64) (err error) {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".adhoc.new.*")
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("%w: %v", ErrNotWritable, err)
		}
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()
	if err = extractBinary(archive, tmp, maxBinary); err != nil {
		return err
	}
	if err = tmp.Chmod(mode); err != nil {
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err = tmp.Sync(); err != nil {
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err = os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("replace %s: %w", dst, err)
	}
	if d, derr := os.Open(dir); derr == nil {
		d.Sync() // best effort: persist the rename
		d.Close()
	}
	return nil
}

var elfMagic = []byte{0x7f, 'E', 'L', 'F'}

// extractBinary copies the "adhoc" regular file of a .tar.gz into w.
func extractBinary(archive []byte, w io.Writer, maxBinary int64) error {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for i := 0; i < maxTarEntries; i++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		if path.Clean(h.Name) != binaryName {
			continue
		}
		if !h.FileInfo().Mode().IsRegular() {
			return fmt.Errorf("archive entry %s is not a regular file", binaryName)
		}
		if h.Size <= 0 || h.Size > maxBinary {
			return fmt.Errorf("archive entry %s has size %d (limit %d)", binaryName, h.Size, maxBinary)
		}
		var head bytes.Buffer
		n, err := io.Copy(io.MultiWriter(w, &limitWriter{w: &head, n: len(elfMagic)}), io.LimitReader(tr, h.Size))
		if err != nil {
			return fmt.Errorf("extract %s: %w", binaryName, err)
		}
		if n != h.Size {
			return fmt.Errorf("extract %s: got %d of %d bytes", binaryName, n, h.Size)
		}
		if !bytes.HasPrefix(head.Bytes(), elfMagic) {
			return fmt.Errorf("archive entry %s is not an ELF executable", binaryName)
		}
		return nil
	}
	return fmt.Errorf("archive does not contain %s", binaryName)
}

// limitWriter keeps the first n bytes written and accepts the rest.
type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(l.n, len(p))
		l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

// clean strips control characters from server-provided text before it is
// shown in an error message.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) ||
			(r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}
