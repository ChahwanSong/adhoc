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
// of every ANTHROPIC_* variable but the model settings (modelVar: a model
// id such as glm-5.3 is shown) and of the proxy variables (a proxy URL may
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
	for _, part := range secretNameParts {
		if strings.Contains(u, part) {
			return true
		}
	}
	if modelVar(u) {
		// A model id or its label (glm-5.3, "Corp GLM"): doctor shows it.
		return false
	}
	return strings.HasPrefix(u, "ANTHROPIC_") || strings.HasSuffix(u, "_PROXY")
}

// modelVar reports whether k (upper case) is one of Claude Code's model
// settings: an id (modelIDVar) or the label of one
// (ANTHROPIC_DEFAULT_*_MODEL_NAME, …_MODEL_DESCRIPTION,
// ANTHROPIC_CUSTOM_MODEL_OPTION_*). Names that also say credential are
// excluded by secretVar first.
func modelVar(k string) bool {
	if modelIDVar(k) || strings.HasPrefix(k, "ANTHROPIC_CUSTOM_MODEL_OPTION") {
		return true
	}
	if rest, ok := strings.CutPrefix(k, "ANTHROPIC_DEFAULT_"); ok {
		return strings.HasSuffix(rest, "_MODEL_NAME") || strings.HasSuffix(rest, "_MODEL_DESCRIPTION")
	}
	return false
}

// modelIDVar reports whether k holds a model id claude sends to the API:
// ANTHROPIC_MODEL, ANTHROPIC_DEFAULT_MODEL, ANTHROPIC_SMALL_FAST_MODEL,
// ANTHROPIC_CUSTOM_MODEL_OPTION and ANTHROPIC_DEFAULT_<ALIAS>_MODEL.
func modelIDVar(k string) bool {
	switch k {
	case "ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_MODEL", "ANTHROPIC_SMALL_FAST_MODEL", "ANTHROPIC_CUSTOM_MODEL_OPTION":
		return true
	}
	rest, ok := strings.CutPrefix(k, "ANTHROPIC_DEFAULT_")
	return ok && len(rest) > len("_MODEL") && strings.HasSuffix(rest, "_MODEL")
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
