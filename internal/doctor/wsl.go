package doctor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// WSL facts (spec §3, design research): a WSL2 VM is terminated about 15 s
// after the last Windows client (wsl.exe, the terminal) exits unless
// %UserProfile%\.wslconfig has [general] instanceIdleTimeout=-1, which WSL
// honours from 2.5.4; Linux processes (tmux, systemd) do not keep it alive.
const (
	EnvWSLConfig      = "ADHOC_WSLCONFIG" // overrides the .wslconfig location
	wslIdleSection    = "general"
	wslIdleKey        = "instanceIdleTimeout"
	wslIdleValue      = "-1"
	interopFile       = "/proc/sys/fs/binfmt_misc/WSLInterop"
	interopLateFile   = "/proc/sys/fs/binfmt_misc/WSLInterop-late"
	windowsUsersGlob  = "/mnt/c/Users/*"
	quickWSLTimeout   = 2 * time.Second
	minWSLVersionText = "2.5.4"
)

var minWSLVersion = [4]int{2, 5, 4, 0}

// wslInfo is what Run learns about WSL up front.
type wslInfo struct {
	is      bool
	version int // 1 or 2; 0 when not WSL
	distro  string
	interop bool
}

// detectWSL reads /proc/version ("microsoft" in the kernel release marks
// WSL, "WSL2"/"microsoft-standard" marks WSL2) and falls back to the
// WSL_DISTRO_NAME/WSL_INTEROP variables for custom kernels.
func detectWSL(env Env) wslInfo {
	var w wslInfo
	pv, _ := env.ReadFile("/proc/version")
	lower := strings.ToLower(string(pv))
	switch {
	case strings.Contains(lower, "microsoft"):
		w.is = true
		w.version = 1
		if strings.Contains(lower, "wsl2") || strings.Contains(lower, "microsoft-standard") {
			w.version = 2
		}
	case env.Getenv("WSL_DISTRO_NAME") != "" || env.Getenv("WSL_INTEROP") != "":
		w.is, w.version = true, 2
	}
	if !w.is {
		return w
	}
	w.distro = env.Getenv("WSL_DISTRO_NAME")
	for _, f := range []string{interopFile, interopLateFile} {
		if b, err := env.ReadFile(f); err == nil {
			if firstLine(string(b)) == "enabled" {
				w.interop = true
				break
			}
		}
	}
	return w
}

// IsWSL reports whether this Linux runs under WSL (see detectWSL).
func IsWSL(env Env) bool { return detectWSL(env.Fill()).is }

// QuickWSL is the launcher's cheap check: whether this is WSL and whether a
// .wslconfig sets [general] instanceIdleTimeout=-1. It runs no Windows
// command: it reads $ADHOC_WSLCONFIG when set, else every
// /mnt/c/Users/*/.wslconfig, and gives up (reporting idleDisabled false)
// after 2 s.
func QuickWSL(env Env) (isWSL bool, idleDisabled bool) {
	env = env.Fill()
	if !detectWSL(env).is {
		return false, false
	}
	ch := make(chan bool, 1)
	go func() {
		files := []string{env.Getenv(EnvWSLConfig)}
		if files[0] == "" {
			files, _ = env.Glob(filepath.Join(windowsUsersGlob, ".wslconfig"))
		}
		for _, f := range files {
			if b, err := env.ReadFile(f); err == nil {
				if v, ok := IdleTimeout(b); ok && v == wslIdleValue {
					ch <- true
					return
				}
			}
		}
		ch <- false
	}()
	select {
	case ok := <-ch:
		return true, ok
	case <-time.After(quickWSLTimeout):
		return true, false
	}
}

// WSLConfigPath locates Windows' %UserProfile%\.wslconfig as a Linux path.
// $ADHOC_WSLCONFIG wins (tests, unusual setups). Otherwise it asks Windows
// (`cmd.exe /c echo %USERPROFILE%`, then `wslpath -u`) and, when that fails
// or yields a directory that does not exist (cmd.exe prints non-ASCII names
// in the OEM code page), scans /mnt/c/Users/* for a profile named like
// $USER (case-insensitive) or the only non-system profile.
//
// It gives up after twice env.Timeout (asking Windows, then scanning
// /mnt/c), so a hung cmd.exe or DrvFs mount cannot hang setup-wsl.
func WSLConfigPath(env Env) (string, error) {
	env = env.Fill()
	type result struct {
		path string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), env.Timeout)
		defer cancel()
		p, err := wslConfigPath(ctx, env)
		ch <- result{p, err}
	}()
	timer := time.NewTimer(2*env.Timeout + grace)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.path, r.err
	case <-timer.C:
		return "", errors.New("cannot locate %UserProfile%: Windows (cmd.exe or the C: drive under /mnt/c) is not responding")
	}
}

func wslConfigPath(ctx context.Context, env Env) (string, error) {
	if p := env.Getenv(EnvWSLConfig); p != "" {
		if !filepath.IsAbs(p) {
			return "", fmt.Errorf("%s %q is not absolute", EnvWSLConfig, p)
		}
		return filepath.Clean(p), nil
	}
	dir, askErr := userProfileDir(ctx, env)
	if askErr == nil {
		return filepath.Join(dir, ".wslconfig"), nil
	}
	dir, scanErr := scanUserProfiles(env)
	if scanErr == nil {
		return filepath.Join(dir, ".wslconfig"), nil
	}
	return "", fmt.Errorf("cannot locate %%UserProfile%%: %v; %v", askErr, scanErr)
}

// userProfileDir asks Windows for %USERPROFILE% and converts it.
func userProfileDir(ctx context.Context, env Env) (string, error) {
	out, err := execCtx(ctx, env.Exec, "cmd.exe", "/c", "echo %USERPROFILE%")
	if err != nil {
		return "", fmt.Errorf("cmd.exe: %w", err)
	}
	win := strings.TrimSpace(DecodeWSLOutput(out))
	if win == "" || strings.Contains(win, "%") || strings.ContainsRune(win, utf8.RuneError) {
		return "", fmt.Errorf("cmd.exe printed %q", win)
	}
	out, err = execCtx(ctx, env.Exec, "wslpath", "-u", win)
	if err != nil {
		return "", fmt.Errorf("wslpath: %w", err)
	}
	dir := strings.TrimSpace(string(out))
	if fi, err := env.Stat(dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	return dir, nil
}

// systemProfiles are /mnt/c/Users entries that are not a person.
var systemProfiles = map[string]bool{
	"all users": true, "default": true, "default user": true, "public": true, "defaultapppool": true,
	"wdagutilityaccount": true,
}

func scanUserProfiles(env Env) (string, error) {
	matches, err := env.Glob(windowsUsersGlob)
	if err != nil {
		return "", err
	}
	user := env.Getenv("USER")
	if user == "" {
		user = env.Getenv("LOGNAME")
	}
	var people []string
	for _, m := range matches {
		fi, err := env.Stat(m)
		if err != nil || !fi.IsDir() || systemProfiles[strings.ToLower(filepath.Base(m))] {
			continue
		}
		if user != "" && strings.EqualFold(filepath.Base(m), user) {
			return m, nil
		}
		people = append(people, m)
	}
	switch len(people) {
	case 0:
		return "", errors.New("no Windows profile under /mnt/c/Users")
	case 1:
		return people[0], nil
	default:
		names := make([]string, len(people))
		for i, p := range people {
			names[i] = filepath.Base(p)
		}
		return "", fmt.Errorf("several Windows profiles (%s) and none is named %q", strings.Join(names, ", "), user)
	}
}

// DecodeWSLOutput converts output of Windows tools to UTF-8 text with LF
// line endings. wsl.exe writes UTF-16LE (with or without BOM); UTF-8 (with
// or without BOM) passes through.
func DecodeWSLOutput(b []byte) string {
	var s string
	switch {
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}):
		s = decodeUTF16LE(b[2:])
	case looksUTF16LE(b):
		s = decodeUTF16LE(b)
	default:
		s = string(bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF}))
	}
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// looksUTF16LE reports whether b is plausibly BOM-less UTF-16LE text: even
// length and, for mostly-ASCII text, a NUL in at least half of the odd
// positions while even positions are rarely NUL.
func looksUTF16LE(b []byte) bool {
	if len(b) < 2 || len(b)%2 != 0 {
		return false
	}
	oddNUL, evenNUL := 0, 0
	for i, c := range b {
		if c != 0 {
			continue
		}
		if i%2 == 1 {
			oddNUL++
		} else {
			evenNUL++
		}
	}
	pairs := len(b) / 2
	return oddNUL*2 >= pairs && evenNUL*4 < pairs
}

func decodeUTF16LE(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return string(utf16.Decode(u))
}

func encodeUTF16LE(s string, bom bool) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 0, 2*len(u)+2)
	if bom {
		out = append(out, 0xFF, 0xFE)
	}
	for _, c := range u {
		out = append(out, byte(c), byte(c>>8))
	}
	return out
}

var versionRE = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)(?:\.(\d+))?`)

// ParseWSLVersion extracts the WSL version from `wsl.exe --version` output
// (already decoded): the first dotted number of the first non-empty line,
// e.g. "WSL version: 2.5.10.0" or a localized "WSL 버전: 2.5.10.0".
func ParseWSLVersion(out string) (string, bool) {
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := versionRE.FindString(line)
		return m, m != ""
	}
	return "", false
}

// parseVersion splits "a.b.c[.d]" into numbers (missing parts are 0).
func parseVersion(s string) ([4]int, bool) {
	var v [4]int
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	for i := 0; i < 4; i++ {
		if m[i+1] != "" {
			v[i], _ = strconv.Atoi(m[i+1])
		}
	}
	return v, true
}

func versionLess(a, b [4]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// IdleTimeout returns the effective instanceIdleTimeout of a .wslconfig
// (the last one set in a [general] section) and whether it is set at all.
// Comments (# or ;) are ignored, as is an inline comment after the value.
func IdleTimeout(content []byte) (string, bool) {
	text, _ := decodeConfig(content)
	value, found := "", false
	section := ""
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if name, ok := sectionName(t); ok {
			section = name
			continue
		}
		if !strings.EqualFold(section, wslIdleSection) {
			continue
		}
		if k, v, ok := keyValue(t); ok && strings.EqualFold(k, wslIdleKey) {
			value, found = v, true
		}
	}
	return value, found
}

func sectionName(t string) (string, bool) {
	if !strings.HasPrefix(t, "[") {
		return "", false
	}
	end := strings.IndexByte(t, ']')
	if end < 0 {
		return "", false
	}
	return strings.TrimSpace(t[1:end]), true
}

// keyValue parses a trimmed "key = value [# comment]" line.
func keyValue(t string) (key, value string, ok bool) {
	if t == "" || t[0] == '#' || t[0] == ';' {
		return "", "", false
	}
	k, v, ok := strings.Cut(t, "=")
	if !ok {
		return "", "", false
	}
	if i := strings.IndexAny(v, "#;"); i >= 0 {
		v = v[:i]
	}
	v = strings.Trim(strings.TrimSpace(v), `"`)
	return strings.TrimSpace(k), v, true
}

// configEncoding records how a .wslconfig was stored so a patch can write it
// back the same way.
type configEncoding struct {
	utf16   bool
	bom     bool // UTF-8 or UTF-16 byte order mark present
	utf8BOM bool
}

func decodeConfig(b []byte) (string, configEncoding) {
	switch {
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}):
		return decodeUTF16LE(b[2:]), configEncoding{utf16: true, bom: true}
	case looksUTF16LE(b):
		return decodeUTF16LE(b), configEncoding{utf16: true}
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return string(b[3:]), configEncoding{bom: true, utf8BOM: true}
	default:
		return string(b), configEncoding{}
	}
}

func (e configEncoding) encode(s string) []byte {
	switch {
	case e.utf16:
		return encodeUTF16LE(s, e.bom)
	case e.utf8BOM:
		return append([]byte{0xEF, 0xBB, 0xBF}, s...)
	default:
		return []byte(s)
	}
}

// PatchWSLConfig returns content with [general] instanceIdleTimeout=-1 and
// whether anything changed. The patch is minimal: an existing
// instanceIdleTimeout in a [general] section has only its value replaced
// (indentation, key spelling, spacing and inline comment kept); otherwise
// the key is added at the end of the first [general] section, or a new
// [general] section is appended. Every other byte is preserved, including a
// UTF-8 or UTF-16 BOM and CRLF line endings (the file's first line ending
// is used for added lines; LF for an empty file). Patching a patched file
// changes nothing.
//
// Call ValidateWSLConfig first: content in an encoding PatchWSLConfig does
// not recognise would get UTF-8 text appended.
func PatchWSLConfig(content []byte) (patched []byte, changed bool) {
	text, enc := decodeConfig(content)
	out, changed := patchText(text)
	if !changed {
		return content, false
	}
	return enc.encode(out), true
}

// ValidateWSLConfig reports content that PatchWSLConfig cannot patch
// safely: UTF-16 big-endian (FE FF), or NUL bytes in a file that was not
// recognised as UTF-16LE (BOM-less UTF-16 with mostly non-ASCII text, or
// another binary encoding). Patching would mix UTF-8 into it, and WSL could
// no longer read the file. Empty content is fine.
func ValidateWSLConfig(content []byte) error {
	switch {
	case bytes.HasPrefix(content, []byte{0xFE, 0xFF}):
		return errors.New("it is UTF-16 big-endian, which setup-wsl does not edit; save it as UTF-8 or UTF-16 LE (Notepad: Save as, Encoding) and run setup-wsl again")
	case bytes.HasPrefix(content, []byte{0xFF, 0xFE}), looksUTF16LE(content):
		return nil
	case bytes.IndexByte(content, 0) >= 0:
		return errors.New("its text encoding is not recognised (it holds NUL bytes but is not UTF-16 LE with a byte order mark); save it as UTF-8 and run setup-wsl again")
	}
	return nil
}

func patchText(s string) (string, bool) {
	eol := "\n"
	if i := strings.IndexByte(s, '\n'); i > 0 && s[i-1] == '\r' {
		eol = "\r\n"
	}
	lines := strings.SplitAfter(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	changed, found := false, false
	inGeneral := false
	insertAfter := -1 // last setting (or the header) of the first [general] section
	firstGeneralDone := false
	for i, line := range lines {
		body := strings.TrimRight(line, "\r\n")
		t := strings.TrimSpace(body)
		if name, ok := sectionName(t); ok {
			if inGeneral {
				firstGeneralDone = true
			}
			inGeneral = strings.EqualFold(name, wslIdleSection)
			if inGeneral && !firstGeneralDone && insertAfter < 0 {
				insertAfter = i
			}
			continue
		}
		if !inGeneral {
			continue
		}
		// Comments after the last setting usually introduce the next
		// section, so the key goes after the last non-comment line.
		if t != "" && t[0] != '#' && t[0] != ';' && !firstGeneralDone {
			insertAfter = i
		}
		k, v, ok := keyValue(t)
		if !ok || !strings.EqualFold(k, wslIdleKey) {
			continue
		}
		found = true
		if v == wslIdleValue {
			continue
		}
		lines[i] = setValue(body, wslIdleValue) + line[len(body):]
		changed = true
	}
	if found {
		return strings.Join(lines, ""), changed
	}

	entry := wslIdleKey + "=" + wslIdleValue
	if insertAfter >= 0 {
		if !strings.HasSuffix(lines[insertAfter], "\n") {
			lines[insertAfter] += eol
		}
		rest := append([]string{entry + eol}, lines[insertAfter+1:]...)
		lines = append(lines[:insertAfter+1], rest...)
		return strings.Join(lines, ""), true
	}

	var b strings.Builder
	b.WriteString(s)
	if s != "" {
		if !strings.HasSuffix(s, "\n") {
			b.WriteString(eol)
		}
		if strings.TrimSpace(lines[len(lines)-1]) != "" {
			b.WriteString(eol) // blank line before the new section
		}
	}
	b.WriteString("[" + wslIdleSection + "]" + eol + entry + eol)
	return b.String(), true
}

// setValue replaces the value of a "key = value [# comment]" line, keeping
// everything around it.
func setValue(body, value string) string {
	eq := strings.IndexByte(body, '=')
	rest := body[eq+1:]
	lead := len(rest) - len(strings.TrimLeft(rest, " \t"))
	tail := ""
	if i := strings.IndexAny(rest, "#;"); i >= 0 {
		tail = rest[i:]
		// keep the spacing between the old value and the comment
		before := strings.TrimRight(rest[:i], " \t")
		tail = rest[len(before):i] + tail
	}
	return body[:eq+1] + rest[:lead] + value + tail
}

// WriteWSLConfig replaces the file at path with patched. When the file
// exists it is first copied to a timestamped backup next to it
// (<path>.adhoc-backup-YYYYMMDD-HHMMSS) and its current content must still
// equal original (it was not edited while the user was asked). The new
// content is written to a temporary file in the same directory and renamed
// into place. It returns the backup path ("" when the file was created).
//
// A symlinked path is resolved first, so the link's target is patched in
// its own directory and the link (a dotfiles or OneDrive setup) is kept.
func WriteWSLConfig(path string, original, patched []byte, now time.Time) (backup string, err error) {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	cur, err := os.ReadFile(path)
	exists := err == nil
	switch {
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return "", err
	case exists && !bytes.Equal(cur, original):
		return "", fmt.Errorf("%s changed since it was read; run setup-wsl again", path)
	case !exists && len(original) != 0:
		return "", fmt.Errorf("%s disappeared since it was read; run setup-wsl again", path)
	}
	mode := os.FileMode(0o644)
	if exists {
		if fi, err := os.Stat(path); err == nil {
			mode = fi.Mode().Perm()
		}
		if backup, err = writeBackup(path, cur, mode, now); err != nil {
			return "", err
		}
	}
	tmp := fmt.Sprintf("%s.adhoc-tmp-%d", path, os.Getpid())
	if err := writeFileSync(tmp, patched, mode); err != nil {
		os.Remove(tmp)
		return backup, err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return backup, err
	}
	return backup, nil
}

func writeBackup(path string, data []byte, mode os.FileMode, now time.Time) (string, error) {
	base := path + ".adhoc-backup-" + now.Format("20060102-150405")
	for n := 1; n < 100; n++ {
		name := base
		if n > 1 {
			name = fmt.Sprintf("%s-%d", base, n)
		}
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("backup: %w", err)
		}
		_, werr := f.Write(data)
		if serr := f.Sync(); werr == nil {
			werr = serr
		}
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(name)
			return "", fmt.Errorf("backup: %w", werr)
		}
		return name, nil
	}
	return "", fmt.Errorf("backup: too many backups named %s*", base)
}

func writeFileSync(name string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if serr := f.Sync(); werr == nil {
		werr = serr
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
