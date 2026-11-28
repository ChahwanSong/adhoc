package doctor

import (
	"regexp"
	"slices"
	"strings"
)

// secretNameParts mark an environment variable whose value is a credential
// (matched against the upper-cased name).
var secretNameParts = []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "AUTH", "COOKIE"}

// SecretValues returns the values doctor must never print: those of
// variables whose name says credential (…_KEY, …_TOKEN, …SECRET…, …AUTH…),
// of every ANTHROPIC_* variable and of the proxy variables (a proxy URL may
// carry user:password), from environ (KEY=VALUE) and from the env block of
// settings.json (settingsEnv). Values shorter than 4 bytes are left out:
// masking them would mangle ordinary text.
func SecretValues(environ []string, settingsEnv map[string]string) []string {
	var out []string
	add := func(k, v string) {
		if len(v) >= 4 && secretVar(k) {
			out = append(out, v)
		}
	}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		add(k, v)
	}
	for k, v := range settingsEnv {
		add(k, v)
	}
	// Longest first: a value that contains another is masked whole.
	slices.SortFunc(out, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return slices.Compact(out)
}

func secretVar(k string) bool {
	u := strings.ToUpper(k)
	if strings.HasPrefix(u, "ANTHROPIC_") || strings.HasSuffix(u, "_PROXY") {
		return true
	}
	for _, part := range secretNameParts {
		if strings.Contains(u, part) {
			return true
		}
	}
	return false
}

// Patterns of credentials that may appear in claude's or a gateway's error
// text without being in any variable doctor can see (a token from a key
// helper, a gateway echoing the header back).
var (
	urlUserinfo  = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s@]+@`)
	authScheme   = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,}`)
	skToken      = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{6,}`)
	keyValuePair = regexp.MustCompile(`(?i)\b((?:api[_-]?key|access[_-]?token|auth[_-]?token|token|secret|password|passwd)["']?\s*[:=]\s*["']?)[^\s"',;}&]{4,}`)
)

// Redact masks in s every value in secrets and anything shaped like a
// credential: the userinfo of a URL (scheme://user:pass@host), Bearer and
// Basic credentials, sk-… keys, and key=value / "key": "value" pairs whose
// key names a token, key, secret or password. Masked text reads "***".
func Redact(s string, secrets []string) string {
	if s == "" {
		return s
	}
	for _, v := range secrets {
		if v != "" {
			s = strings.ReplaceAll(s, v, "***")
		}
	}
	s = urlUserinfo.ReplaceAllString(s, "${1}***@")
	s = authScheme.ReplaceAllString(s, "${1} ***")
	s = skToken.ReplaceAllString(s, "sk-***")
	s = keyValuePair.ReplaceAllString(s, "${1}***")
	return s
}
