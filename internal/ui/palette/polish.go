package palette

import (
	"path/filepath"

	"github.com/charmbracelet/x/ansi"

	"github.com/ChahwanSong/adhoc/internal/reports"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/usage"
)

// maxReportItems is how many of the newest reports get an "Open report"
// item.
const maxReportItems = 20

// polishItems are the v0.9 actions: the Reports tab (reportsKey is its
// global key), the report server, the newest reports, token usage,
// Claude's background sessions and self-update.
func polishItems(s rpc.Snapshot, env Env, sep, reportsKey string, rpcCall func(string, any) func() error) []Item {
	var items []Item
	action := func(title, sub, key string, run func() error) {
		items = append(items, Item{Kind: KindAction, Title: title, Subtitle: sub, Key: key, Run: run})
	}
	if env.Call != nil {
		action("Reports", "the Reports tab: HTML reports, open in the browser", reportsKey,
			rpcCall(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusReports}))
		if s.ReportsURL != "" {
			off := false
			action("Stop report server", "serving at "+reports.DisplayURL(s.ReportsURL, "…"), "",
				rpcCall(rpc.MethodReportsServe, rpc.ReportsServeParams{On: &off}))
		} else {
			on := true
			action("Start report server", "serve the reports on 127.0.0.1 (adhoc report serve)", "",
				rpcCall(rpc.MethodReportsServe, rpc.ReportsServeParams{On: &on}))
		}
		for i, r := range s.Reports {
			if i == maxReportItems {
				break
			}
			title := cleanLine(ansi.Strip(r.Title))
			if title == "" {
				title = cleanLine(reports.Clean(filepath.Base(r.Path)))
			}
			if rs := []rune(title); len(rs) > 48 {
				title = string(rs[:47]) + "…"
			}
			// reports.Clean, as the sidebar and `adhoc report list` draw
			// paths: control characters go rather than turning into spaces.
			action("Open report "+title, shortPath(cleanLine(reports.Clean(r.Path)), env.Home), "",
				rpcCall(rpc.MethodReportsOpen, rpc.ReportsOpenParams{Path: r.Path}))
		}
		for _, b := range s.BG {
			if !b.Attachable {
				continue
			}
			name := cleanLine(b.Name)
			if name == "" {
				name = cleanLine(b.ID)
			}
			sub := "claude attach " + cleanLine(b.ID)
			if st := cleanLine(b.State); st != "" {
				sub = st + sep + sub
			}
			action("Attach Claude BG "+name, sub, "", rpcCall(rpc.MethodBGAttach, rpc.BGAttachParams{ID: b.ID}))
		}
	}
	if env.Exec != nil {
		sub := "tokens per session (adhoc usage)"
		if s.UsageToday != nil {
			sub = usage.Format(s.UsageToday.Total()) + " tokens today" + sep + "adhoc usage"
		}
		action("Token usage", sub, "", func() error { return env.Exec(true, "usage") })
		action("Claude background sessions", "claude agents --json, read-only (adhoc bg list)", "",
			func() error { return env.Exec(true, "bg", "list", "--refresh") })
		action("Update: check for a new release", "compare with the latest GitHub release (adhoc self-update --check)", "",
			func() error { return env.Exec(true, "self-update", "--check") })
		if env.Confirm != nil {
			action("Update: install the latest release", "install the latest release over this binary (adhoc self-update)", "", func() error {
				ok, err := env.Confirm("Install the latest adhoc release over the running binary?")
				if err != nil || !ok {
					return err
				}
				return env.Exec(true, "self-update")
			})
		}
	}
	return items
}
