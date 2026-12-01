package cli

// This file holds the v0.9 commands: report list|open|serve (the Reports
// tab's operations), usage (token usage per session), bg list|attach
// (Claude Code's background sessions) and self-update.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/reports"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/selfupdate"
	"github.com/ChahwanSong/adhoc/internal/usage"
)

// reportsOpenTimeout bounds reports.open: the opener alone may take 5 s.
const reportsOpenTimeout = 12 * time.Second

func (a *app) cmdReport(args []string) error {
	if len(args) == 0 {
		return usagef("report: want list|open|serve")
	}
	switch args[0] {
	case "list", "ls":
		return a.reportList(args[1:])
	case "open":
		return a.reportOpen(args[1:])
	case "serve":
		return a.reportServe(args[1:])
	}
	return usagef("report: unknown subcommand %q (want list|open|serve)", args[0])
}

func (a *app) reportList(args []string) error {
	fs := flag.NewFlagSet("report list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the reports as JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("report list: unexpected argument %q", pos[0])
	}
	var res rpc.ReportsResult
	if err := a.call(rpc.MethodReportsList, nil, &res); err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a, res)
	}
	if len(res.Reports) == 0 {
		dirs := strings.Join(res.Dirs, ", ")
		if dirs == "" {
			dirs = "~/reports"
		}
		fmt.Fprintf(a.stdout, "no reports (HTML files in %s, a session's reports/ directory, or written by a session)\n", reports.Clean(dirs))
	} else {
		names := a.sessionNames()
		rows := [][]string{{"#", "AGE", "SIZE", "SESSION", "TITLE", "PATH"}}
		for i, r := range res.Reports {
			rows = append(rows, []string{strconv.Itoa(i + 1), ageText(r.ModTime), sizeText(r.Size),
				oneLine(names[r.Session]), reports.Clean(r.Title), reports.Clean(r.Path)})
		}
		writeColumns(a.stdout, rows, 2)
	}
	if res.URL != "" {
		fmt.Fprintf(a.stdout, "server: %s\n", reports.Clean(res.URL))
	}
	return nil
}

// sessionNames maps session ids to names (empty when the daemon does not
// answer state.get).
func (a *app) sessionNames() map[string]string {
	var snap rpc.Snapshot
	out := map[string]string{}
	if a.call(rpc.MethodStateGet, nil, &snap) == nil {
		for _, v := range snap.Sessions {
			out[v.ID] = v.Name
		}
	}
	return out
}

// reportOpen opens a report: an absolute path, a number of `report
// list`, or a unique part of a title or file name.
func (a *app) reportOpen(args []string) error {
	fs := flag.NewFlagSet("report open", flag.ContinueOnError)
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("report open: want <number|path|title>")
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	arg := pos[0]
	var res rpc.ReportsResult
	if err := callAt(p, rpc.MethodReportsList, nil, &res); err != nil {
		if filepath.IsAbs(arg) && reports.IsReportPath(arg) && isConnErr(err) {
			// No daemon: open the file directly from here.
			if err := reports.NewOpenerEnv(a.getenv).Open(context.Background(), filepath.Clean(arg)); err != nil {
				return err
			}
			fmt.Fprintf(a.stdout, "opened %s\n", reports.Clean(arg))
			return nil
		}
		return err
	}
	path, err := pickReport(res.Reports, arg)
	if err != nil {
		return err
	}
	var open rpc.ReportsOpenResult
	err = callAtTimeout(p, rpc.MethodReportsOpen, rpc.ReportsOpenParams{Path: path}, &open, reportsOpenTimeout)
	if err != nil {
		return err
	}
	if open.OpenError != "" {
		// An explicit command: the full URL is printed for the user to paste.
		fmt.Fprintf(a.stdout, "could not open a browser: %s\nurl: %s\n", reports.Clean(open.OpenError), reports.Clean(open.URL))
		return exitError(1)
	}
	fmt.Fprintf(a.stdout, "opened %s\n", reports.Clean(path))
	if open.URL != "" {
		fmt.Fprintf(a.stdout, "url: %s\n", reports.Clean(open.URL))
	} else if res.URL != "" {
		// The server runs but serves only the listed reports (not a
		// flow's report).
		fmt.Fprintln(a.stdout, "url: none (the report server serves only the reports 'adhoc report list' shows)")
	} else {
		fmt.Fprintln(a.stdout, "url: none while the report server is off ('adhoc report serve' starts it)")
	}
	return nil
}

// isConnErr reports a daemon that could not be reached.
func isConnErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "daemon not reachable")
}

// pickReport resolves arg against list: an absolute path (as is), a
// 1-based number, or a case-insensitive part of exactly one title or file
// name.
func pickReport(list []rpc.ReportView, arg string) (string, error) {
	if filepath.IsAbs(arg) {
		return filepath.Clean(arg), nil
	}
	if n, err := strconv.Atoi(arg); err == nil {
		if n < 1 || n > len(list) {
			return "", fmt.Errorf("no report #%d (adhoc report list shows %d)", n, len(list))
		}
		return list[n-1].Path, nil
	}
	q := strings.ToLower(arg)
	var hits []string
	for _, r := range list {
		if strings.Contains(strings.ToLower(r.Title), q) || strings.Contains(strings.ToLower(filepath.Base(r.Path)), q) {
			hits = append(hits, r.Path)
		}
	}
	switch len(hits) {
	case 0:
		return "", fmt.Errorf("no report matches %q", oneLine(arg))
	case 1:
		return hits[0], nil
	}
	return "", fmt.Errorf("%d reports match %q; use the number from adhoc report list", len(hits), oneLine(arg))
}

func (a *app) reportServe(args []string) error {
	fs := flag.NewFlagSet("report serve", flag.ContinueOnError)
	stop := fs.Bool("stop", false, "stop the report server")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("report serve: unexpected argument %q", pos[0])
	}
	on := !*stop
	var res rpc.ReportsServeResult
	if err := a.call(rpc.MethodReportsServe, rpc.ReportsServeParams{On: &on}, &res); err != nil {
		return err
	}
	if res.Running {
		fmt.Fprintf(a.stdout, "serving reports at %s (127.0.0.1 only; 'adhoc report serve --stop' stops it)\n", reports.Clean(res.URL))
	} else {
		fmt.Fprintln(a.stdout, "report server stopped")
	}
	return nil
}

// cmdUsage prints the token usage of every session: all of it and since
// --since (default: today).
func (a *app) cmdUsage(args []string) error {
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the usage as JSON")
	since := fs.String("since", "", "window start: a duration such as 24h or 7d, a date (2026-11-29) or an RFC 3339 time (default: today); counted by whole hours, at most the last 8 days")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("usage: unexpected argument %q", pos[0])
	}
	var params rpc.UsageParams
	label := "TODAY"
	if *since != "" {
		t, err := parseSince(*since, time.Now())
		if err != nil {
			return usagef("usage: --since: %v", err)
		}
		params.Since, label = t, "SINCE "+*since
		if oldest := time.Now().Add(-usage.Retention); t.Before(oldest) {
			fmt.Fprintf(a.stderr, "note: hourly usage is kept for %d days; the SINCE column starts at %s\n",
				int(usage.Retention/(24*time.Hour)), oldest.Truncate(time.Hour).Local().Format("2006-01-02 15:04"))
		}
	}
	var res rpc.UsageResult
	if err := a.call(rpc.MethodUsageGet, params, &res); err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a, res)
	}
	if len(res.Sessions) == 0 {
		fmt.Fprintln(a.stdout, "no sessions")
		return nil
	}
	f := usage.Format
	rows := [][]string{{"NAME", "TOTAL", strings.ToUpper(label), "INPUT", "OUTPUT", "CACHE READ", "CACHE WRITE", "MSGS"}}
	for _, s := range res.Sessions {
		rows = append(rows, []string{oneLine(s.Name), f(s.Total.Total()), f(s.Since.Total()), f(s.Total.Input),
			f(s.Total.Output), f(s.Total.CacheRead), f(s.Total.CacheWrite), strconv.FormatInt(s.Messages, 10)})
	}
	if !res.Killed.IsZero() {
		// Sessions killed in the window: only their windowed usage is kept.
		rows = append(rows, []string{"(killed sessions)", "-", f(res.Killed.Total()), "", "", "", "", ""})
	}
	t := res.Total
	rows = append(rows, []string{"(all)", f(t.Total()), f(res.SinceTotal.Total()), f(t.Input), f(t.Output),
		f(t.CacheRead), f(t.CacheWrite), ""})
	writeColumns(a.stdout, rows, 2)
	if !res.Killed.IsZero() {
		// Field demo core I10: "(all)" TOTAL below its TODAY read as an error.
		fmt.Fprintf(a.stdout, "TOTAL covers the live sessions only; killed sessions count in the %s column\n", strings.ToUpper(label))
	}
	fmt.Fprintf(a.stdout, "today: %s tokens (since %s)\n", f(res.Today.Total()), usage.StartOfDay(time.Now()).Format("2006-01-02 15:04"))
	return nil
}

// parseSince reads --since: a Go duration ("24h", "90m"), a number of
// days ("7d"), a date ("2026-11-29", local midnight) or an RFC 3339 time.
func parseSince(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if d, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(d); err == nil && n >= 0 {
			return now.Add(-time.Duration(n) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return time.Time{}, fmt.Errorf("negative duration %q", s)
		}
		return now.Add(-d), nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, now.Location()); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%q is not a duration (24h, 7d), a date (2006-01-02) or an RFC 3339 time", s)
}

func (a *app) cmdBG(args []string) error {
	if len(args) == 0 {
		return usagef("bg: want list|attach <id>")
	}
	switch args[0] {
	case "list", "ls":
		fs := flag.NewFlagSet("bg list", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the background sessions as JSON")
		refresh := fs.Bool("refresh", false, "ask claude now instead of using the last 30 s poll")
		pos, err := parseFlags(fs, args[1:])
		if err != nil {
			return err
		}
		if len(pos) != 0 {
			return usagef("bg list: unexpected argument %q", pos[0])
		}
		var res rpc.BGListResult
		if err := a.callTimeout(rpc.MethodBGList, rpc.BGListParams{Refresh: *refresh}, &res, 20*time.Second); err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(a, res)
		}
		if res.Reason != "" {
			fmt.Fprintf(a.stdout, "Claude background sessions are not available: %s\n", reports.Clean(res.Reason))
			return nil
		}
		if len(res.Sessions) == 0 {
			fmt.Fprintln(a.stdout, "no Claude background sessions")
			return nil
		}
		rows := [][]string{{"ID", "NAME", "STATE", "AGE", "ATTACHED", "CWD"}}
		for _, s := range res.Sessions {
			attached := ""
			if s.Attached != "" {
				attached = shortID(s.Attached)
			}
			state := s.State
			if s.WaitingFor != "" {
				state += ": " + s.WaitingFor
			}
			rows = append(rows, []string{reports.Clean(s.ID), oneLine(s.Name), oneLine(state), ageText(s.StartedAt),
				attached, reports.Clean(s.Cwd)})
		}
		writeColumns(a.stdout, rows, 2)
		return nil
	case "attach":
		if len(args) != 2 {
			return usagef("bg attach: want <id>")
		}
		var res rpc.NewResult
		if err := a.call(rpc.MethodBGAttach, rpc.BGAttachParams{ID: args[1]}, &res); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "attached in session %s\n", shortID(res.ID))
		return nil
	}
	return usagef("bg: unknown subcommand %q (want list|attach)", args[0])
}

// callTimeout is call with its own timeout.
func (a *app) callTimeout(method string, params, result any, timeout time.Duration) error {
	p, err := a.paths()
	if err != nil {
		return err
	}
	return callAtTimeout(p, method, params, result, timeout)
}

// cmdSelfUpdate replaces the running binary with a GitHub release
// (checksum verified, atomic rename), or only reports with --check.
func (a *app) cmdSelfUpdate(args []string) error {
	fs := flag.NewFlagSet("self-update", flag.ContinueOnError)
	check := fs.Bool("check", false, "only report whether an update is available")
	version := fs.String("version", "", "install this release tag (vX.Y.Z) instead of the latest")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("self-update: unexpected argument %q", pos[0])
	}
	opts := selfupdate.Options{Current: a.version, Version: *version, Check: *check}
	if a.updateOptions != nil {
		a.updateOptions(&opts)
	}
	res, err := selfupdate.Run(context.Background(), opts)
	if err != nil {
		if errors.Is(err, selfupdate.ErrNotWritable) {
			return fmt.Errorf("%w; reinstall with the install script, or run adhoc self-update as the binary's owner", err)
		}
		return err
	}
	cur := res.Current
	if cur == "" {
		cur = "dev"
	}
	switch {
	case res.Updated:
		fmt.Fprintf(a.stdout, "%s %s: %s -> %s\n", updateVerb(cur, res.Latest), res.Path, cur, res.Latest)
		fmt.Fprintln(a.stdout, "the claude plugin is reinstalled when adhoc next starts; sessions keep running.")
		fmt.Fprintln(a.stdout, "restart the daemon to use the new version now: adhoc restart-daemon")
	case res.UpdateAvailable:
		fmt.Fprintf(a.stdout, "adhoc %s -> %s available\n", cur, res.Latest)
		if res.Blocked != "" {
			fmt.Fprintf(a.stdout, "cannot replace %s: %s\n", res.Path, reports.Clean(res.Blocked))
		} else if *check {
			fmt.Fprintln(a.stdout, "run 'adhoc self-update' to install it")
		}
	default:
		fmt.Fprintf(a.stdout, "adhoc %s is up to date (latest %s)\n", cur, res.Latest)
	}
	if res.ReleaseURL != "" {
		fmt.Fprintf(a.stdout, "changelog: %s\n", reports.Clean(res.ReleaseURL))
	}
	return nil
}

func writeJSON(a *app, v any) error {
	enc := json.NewEncoder(a.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// ageText is how long ago t was ("-" when unknown).
func ageText(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + "d"
}

// sizeText is a file size for tables ("812B", "12K", "3.4M").
func sizeText(n int64) string {
	switch {
	case n < 1024:
		return strconv.FormatInt(max(n, 0), 10) + "B"
	case n < 1024*1024:
		return strconv.FormatInt(n/1024, 10) + "K"
	}
	return strconv.FormatFloat(float64(n)/(1024*1024), 'f', 1, 64) + "M"
}

// updateVerb says what self-update did going from cur to installed:
// "downgraded" for an older --version (field demo orch I4: it said
// "updated"), else "updated".
func updateVerb(cur, installed string) string {
	if c, err := selfupdate.CompareVersions(installed, cur); err == nil && c < 0 {
		return "downgraded"
	}
	return "updated"
}
