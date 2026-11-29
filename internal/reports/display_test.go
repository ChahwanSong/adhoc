package reports

import (
	"strings"
	"testing"
)

func TestDisplayURLHidesToken(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef"
	for in, want := range map[string]string{
		"http://127.0.0.1:7337/" + tok:                            "http://127.0.0.1:7337/…",
		"http://127.0.0.1:7337/" + tok + "/home/u/reports/a.html": "http://127.0.0.1:7337/…",
		"http://127.0.0.1:7337/":                                  "http://127.0.0.1:7337",
		"http://127.0.0.1:7337":                                   "http://127.0.0.1:7337",
		"weird\x1b[31m":                                           "weird[31m",
	} {
		got := DisplayURL(in, "…")
		if got != want {
			t.Errorf("DisplayURL(%q) = %q, want %q", in, got, want)
		}
		if strings.Contains(got, tok) {
			t.Errorf("DisplayURL(%q) leaks the token: %q", in, got)
		}
	}
}
