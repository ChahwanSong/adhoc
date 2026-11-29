package reports

import "strings"

// DisplayURL is a report-server URL as it may be drawn on screen: scheme
// and host:port, then ellipsis when the URL has a path. The path starts
// with the server's capability token (Server.Start), a secret that must
// not appear in a TUI, a flash message or a screenshot; the full URL is
// only copied to the clipboard or printed by an explicit CLI command.
func DisplayURL(raw, ellipsis string) string {
	rest, ok := strings.CutPrefix(raw, "http://")
	if !ok {
		return Clean(raw)
	}
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		if i+1 < len(rest) {
			return Clean("http://"+rest[:i]) + "/" + ellipsis
		}
		rest = rest[:i]
	}
	return Clean("http://" + rest)
}
