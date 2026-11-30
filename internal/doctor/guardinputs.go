package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/remote"
)

// GuardInputsID is the id of the check that lists the files the remote
// guard reads (plan v0.10 Task 2, D2).
const GuardInputsID = "guard.inputs"

// GuardDenyHeading introduces the suggested permissions.deny rules that
// `adhoc doctor` prints after its table. adhoc never writes them.
const GuardDenyHeading = "Suggested extra layer (merge into ~/.claude/settings.json yourself; adhoc never writes it):"

// checkGuardInputs reports the files that control the remote guard (the
// adhoc guard asks before claude changes them) and, as its hint, the
// Claude Code permissions.deny rules that would block edits to them as an
// extra layer. It reads the ssh config (for its Includes) and writes
// nothing.
func checkGuardInputs(_ context.Context, r *runner) Check {
	set, err := remote.GuardInputFiles(r.env.Paths, func(k string) string {
		if k == "CLAUDE_PLUGIN_ROOT" {
			return "" // doctor's own environment says nothing about sessions' plugin
		}
		return r.env.Getenv(k)
	})
	rules := GuardDenyRules(set, r.env.Paths.Home)
	detail := fmt.Sprintf("%d files control the remote guard; adhoc guard asks before claude changes them", len(set.Paths()))
	// Rules already in ~/.claude/settings.json (read only) are not
	// suggested again.
	if have := r.claudeDenyRules(); len(have) > 0 {
		var missing []string
		for _, rule := range rules {
			if !slices.Contains(have, rule) {
				missing = append(missing, rule)
			}
		}
		if len(missing) == 0 {
			detail += "; permissions.deny already blocks edits to them"
		}
		rules = missing
	}
	hint := ""
	if len(rules) > 0 {
		b, _ := json.Marshal(rules)
		hint = string(b)
	}
	if err != nil {
		return Check{Status: LevelWarn, Detail: detail + " (not all known: " + oneLine(stripControl(err.Error())) + ")", Hint: hint}
	}
	return Check{Status: LevelOK, Detail: detail, Hint: hint}
}

// claudeDenyRules are the permissions.deny rules of ~/.claude/settings.json
// (nil when it cannot be read).
func (r *runner) claudeDenyRules() []string {
	b, err := r.env.ReadFile(filepath.Join(r.env.Paths.ClaudeHome, "settings.json"))
	if err != nil {
		return nil
	}
	var doc struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return nil
	}
	return doc.Permissions.Deny
}

// claudeConfigRules deny edits to the Claude Code settings that could
// switch the guard's hooks off (disableAllHooks, enabledPlugins): the
// user's settings and a project's local settings; and to ~/.claude.json,
// whose mcpServers (user and per-project) load into every session.
var claudeConfigRules = []string{"Edit(~/.claude/settings.json)", "Edit(.claude/settings.local.json)", "Edit(~/.claude.json)"}

// GuardDenyRules returns Claude Code permission rules that deny edits to
// every protected file: Edit(<file>) per file (the adhoc executable the
// plugin runs included) and Include pattern, Edit(<dir>/**) per protected
// directory (the plugin), and the Claude settings that could turn hooks
// off. One Edit rule covers every file-editing tool. Paths under home are
// written ~/rel, others //abs (Claude Code's absolute-path form).
func GuardDenyRules(set *remote.ProtectedFiles, home string) []string {
	var out []string
	add := func(r string) {
		for _, x := range out {
			if x == r {
				return
			}
		}
		out = append(out, r)
	}
	for _, f := range set.Files() {
		add("Edit(" + ruleForm(f, home) + ")")
	}
	for _, g := range set.Globs() {
		add("Edit(" + ruleForm(g, home) + ")")
	}
	for _, d := range set.Dirs() {
		add("Edit(" + ruleForm(d, home) + "/**)")
	}
	for _, r := range claudeConfigRules {
		add(r)
	}
	return out
}

// ruleForm writes an absolute path as a permission rule path.
func ruleForm(p, home string) string {
	home = filepath.Clean(home)
	if home != "" && home != "/" && home != "." {
		if rest, ok := strings.CutPrefix(p, home+"/"); ok {
			return "~/" + rest
		}
	}
	return "/" + p
}

// TakeGuardDenySnippet prepares the text report: it returns checks with
// the guard.inputs hint (the rules as one JSON line) replaced by a
// pointer, and the snippet to print after the table (the heading and a
// settings object to merge, {"permissions": {"deny": [...]}}, as indented
// JSON); "" when there is nothing to suggest. The JSON report keeps the
// hint as it is.
func TakeGuardDenySnippet(checks []Check) ([]Check, string) {
	out := make([]Check, len(checks))
	copy(out, checks)
	for i, c := range out {
		if c.ID != GuardInputsID || c.Hint == "" {
			continue
		}
		var rules []string
		if json.Unmarshal([]byte(c.Hint), &rules) != nil || len(rules) == 0 {
			return out, ""
		}
		obj := map[string]map[string][]string{"permissions": {"deny": rules}}
		pretty, err := json.MarshalIndent(obj, "", "  ")
		if err != nil {
			return out, ""
		}
		out[i].Hint = "suggested permissions.deny rules below"
		return out, GuardDenyHeading + "\n" + string(pretty)
	}
	return out, ""
}
