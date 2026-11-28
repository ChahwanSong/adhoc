package notify

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"strings"
	"sync"
	"unicode/utf16"
)

// probeTimeout bounds the one-off LanguageMode probe. powershell.exe
// starts slowly under WSL (1-3 s cold), so it gets the toast budget.
const probeTimeout = ToastTimeout

// toastEnv is the outside world WSLToastAvailable and showToast touch;
// tests replace it.
type toastEnv struct {
	getenv   func(string) string
	readFile func(string) ([]byte, error)
	lookPath func(string) (string, error)
	// run executes powershell.exe with a script and returns its stdout.
	run func(ctx context.Context, script string) (string, error)
}

var env = toastEnv{
	getenv:   os.Getenv,
	readFile: os.ReadFile,
	lookPath: exec.LookPath,
	run:      runPowerShell,
}

var (
	toastOnce sync.Once
	toastOK   bool
)

// WSLToastAvailable reports whether Windows toasts can be shown: running
// under WSL, powershell.exe on PATH, and its LanguageMode is FullLanguage
// (ConstrainedLanguage disables toasts). The result is computed once and
// cached.
func WSLToastAvailable() bool {
	toastOnce.Do(func() { toastOK = probeToast(env) })
	return toastOK
}

// toastAvailable is the hook Notify uses; tests swap it to avoid the probe.
var toastAvailable = WSLToastAvailable

func probeToast(e toastEnv) bool {
	if !isWSL(e) {
		return false
	}
	if _, err := e.lookPath("powershell.exe"); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	out, err := e.run(ctx, "$ExecutionContext.SessionState.LanguageMode")
	return err == nil && strings.TrimSpace(out) == "FullLanguage"
}

// isWSL detects WSL 1/2: the interop variables WSL sets for every process,
// or a Microsoft kernel.
func isWSL(e toastEnv) bool {
	if e.getenv("WSL_DISTRO_NAME") != "" || e.getenv("WSL_INTEROP") != "" {
		return true
	}
	for _, f := range []string{"/proc/sys/kernel/osrelease", "/proc/version"} {
		if b, err := e.readFile(f); err == nil && strings.Contains(strings.ToLower(string(b)), "microsoft") {
			return true
		}
	}
	return false
}

// showToast runs the WinRT toast script, bounded by ToastTimeout. Errors
// are dropped (best effort).
func showToast(title, body string) {
	ctx, cancel := context.WithTimeout(context.Background(), ToastTimeout)
	defer cancel()
	_, _ = env.run(ctx, toastScript(title, body))
}

// powerShellAppID is the AppUserModelID Windows PowerShell registers; an
// unregistered id makes CreateToastNotifier silently show nothing.
const powerShellAppID = `{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe`

// toastScript builds the WinRT toast script. Text is inserted as XML text
// nodes (no XML escaping needed) inside PowerShell single-quoted strings.
func toastScript(title, body string) string {
	return strings.Join([]string{
		`$ErrorActionPreference='Stop'`,
		`[Windows.UI.Notifications.ToastNotificationManager,Windows.UI.Notifications,ContentType=WindowsRuntime]>$null`,
		`[Windows.Data.Xml.Dom.XmlDocument,Windows.Data.Xml.Dom.XmlDocument,ContentType=WindowsRuntime]>$null`,
		`$x=[Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02)`,
		`$t=$x.GetElementsByTagName('text')`,
		`$t.Item(0).AppendChild($x.CreateTextNode(` + psQuote(title) + `))>$null`,
		`$t.Item(1).AppendChild($x.CreateTextNode(` + psQuote(body) + `))>$null`,
		`[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier(` + psQuote(powerShellAppID) + `).Show([Windows.UI.Notifications.ToastNotification]::new($x))`,
	}, "\n")
}

// psQuote returns s as a PowerShell single-quoted string literal.
// PowerShell also treats the typographic quotes U+2018..U+201B as single
// quotes, so they are normalised before doubling.
func psQuote(s string) string {
	s = strings.NewReplacer("‘", "'", "’", "'", "‚", "'", "‛", "'").Replace(s)
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// encodeCommand encodes a script for powershell.exe -EncodedCommand
// (base64 of UTF-16LE). Unlike -Command it survives the WSL interop
// argv -> Windows command line conversion without any quoting concerns.
func encodeCommand(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func runPowerShell(ctx context.Context, script string) (string, error) {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", encodeCommand(script))
	cmd.Stdin = nil
	out, err := cmd.Output()
	return string(out), err
}
