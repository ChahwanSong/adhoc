package sidebar

import "testing"

// TestServerDisplayURLHidesToken: the report server's capability token is
// a secret and never drawn on screen; only scheme and host:port are.
func TestServerDisplayURLHidesToken(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef"
	for in, want := range map[string]string{
		"http://127.0.0.1:7337/" + tok:       "http://127.0.0.1:7337/…",
		"http://127.0.0.1:7337/" + tok + "/": "http://127.0.0.1:7337/…",
		"http://127.0.0.1:7337":              "http://127.0.0.1:7337",
		"weird":                              "weird",
	} {
		if got := serverDisplayURL(in, "…"); got != want {
			t.Errorf("serverDisplayURL(%q) = %q, want %q", in, got, want)
		}
	}
}
