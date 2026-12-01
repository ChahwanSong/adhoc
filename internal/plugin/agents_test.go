package plugin

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/orchestrate"
)

// frontmatter is a parsed "---"-delimited YAML header with one plain
// "key: value" scalar per line (the only form the embedded files use).
type frontmatter struct {
	fields map[string]string
	keys   []string // in file order
	body   string
}

// parseFrontmatter parses doc's header strictly enough to catch what would
// make Claude Code mis-read it: a missing delimiter, duplicate keys, or a
// value YAML would not read as the intended plain string.
func parseFrontmatter(t *testing.T, name, doc string) frontmatter {
	t.Helper()
	rest, ok := strings.CutPrefix(doc, "---\n")
	if !ok {
		t.Fatalf("%s: does not start with a --- frontmatter line", name)
	}
	header, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		t.Fatalf("%s: frontmatter is not closed by ---", name)
	}
	fm := frontmatter{fields: map[string]string{}, body: body}
	for i, line := range strings.Split(header, "\n") {
		key, val, ok := strings.Cut(line, ": ")
		if !ok || key == "" || strings.ContainsAny(key, " \t") {
			t.Errorf("%s: frontmatter line %d %q is not `key: value`", name, i+1, line)
			continue
		}
		if _, dup := fm.fields[key]; dup {
			t.Errorf("%s: duplicate frontmatter key %q", name, key)
		}
		if why := plainScalarProblem(val); why != "" {
			t.Errorf("%s: %s value %q %s; quote it or reword", name, key, val, why)
		}
		fm.fields[key] = val
		fm.keys = append(fm.keys, key)
	}
	return fm
}

// plainScalarProblem reports why v would not parse as the same YAML plain
// string, or "" when it does.
func plainScalarProblem(v string) string {
	switch {
	case strings.TrimSpace(v) != v || v == "":
		return "is empty or has surrounding space"
	case strings.ContainsAny(v[:1], "!&*{}[]|>'\"%@`#,?:-"):
		return "starts with a YAML indicator"
	case strings.Contains(v, ": "), strings.HasSuffix(v, ":"):
		return "contains `: ` (a nested mapping)"
	case strings.Contains(v, " #"):
		return "contains ` #` (a comment)"
	}
	return ""
}

func TestPlainScalarProblem(t *testing.T) {
	for v, bad := range map[string]bool{
		"Read-only explorer. Use to locate code - never edits.": false,
		"<task>":                   false,
		"Read, Grep, Glob":         false,
		"adhoc:orchestrate <task>": false,
		"Use when: things break":   true,
		"ends with colon:":         true,
		"see issue #12":            true,
		"- a list item":            true,
		"'quoted'":                 true,
		"[a, b]":                   true,
		" padded":                  true,
		"":                         true,
	} {
		if got := plainScalarProblem(v) != ""; got != bad {
			t.Errorf("plainScalarProblem(%q) bad = %v, want %v", v, got, bad)
		}
	}
}

// toolList splits a comma-separated frontmatter tools value.
func toolList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

var (
	// readOnlyRoles must not be able to edit files (plan v0.5 Global
	// Constraints).
	readOnlyRoles = []string{"explorer", "reviewer", "researcher", "planner"}
	// noLocalEditRoles work through Bash on other machines and never edit
	// local files with the file tools (spec §6.6(a): tools narrowed per
	// role).
	noLocalEditRoles = []string{"remote-ops"}
	// writeTools are the tools that modify files directly.
	writeTools = []string{"Edit", "Write", "MultiEdit", "NotebookEdit"}
	// agentKeys are the frontmatter keys role agents may use. Plugin agents
	// ignore permissionMode, hooks, mcpServers and initialPrompt, so those
	// must not appear (they would silently do nothing).
	agentKeys = []string{"name", "description", "model", "tools", "disallowedTools"}
	skillKeys = []string{"name", "description", "argument-hint", "disable-model-invocation"}
)

// installed installs the plugin into a temporary data dir and returns the
// plugin directory.
func installed(t *testing.T) string {
	t.Helper()
	dir, err := Install(t.TempDir(), "/opt/adhoc/bin/adhoc", "0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAgentsInstalled(t *testing.T) {
	if orchestrate.Namespace != Name {
		t.Fatalf("orchestrate.Namespace = %q, want plugin name %q", orchestrate.Namespace, Name)
	}
	dir := installed(t)
	paths, err := filepath.Glob(filepath.Join(dir, "agents", "*"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range paths {
		got = append(got, filepath.Base(p))
	}
	var want []string
	for _, r := range orchestrate.RoleNames() {
		want = append(want, r+".md")
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("installed agents = %q, want %q", got, want)
	}
	if len(got) != 9 {
		t.Fatalf("%d agents installed, want 9", len(got))
	}

	for _, role := range orchestrate.RoleNames() {
		file := filepath.Join(dir, "agents", role+".md")
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		fm := parseFrontmatter(t, role+".md", string(b))
		for _, k := range fm.keys {
			if !slices.Contains(agentKeys, k) {
				t.Errorf("%s: frontmatter key %q not allowed (want one of %q)", role, k, agentKeys)
			}
		}
		if fm.fields["name"] != role {
			t.Errorf("%s: name %q, want %q (must match the file and contain no ':')", role, fm.fields["name"], role)
		}
		if d := fm.fields["description"]; len(d) < 60 || len(d) > 400 {
			t.Errorf("%s: description is %d bytes, want a crisp 60-400", role, len(d))
		}
		if fm.fields["model"] != "inherit" {
			t.Errorf("%s: model %q, want inherit", role, fm.fields["model"])
		}

		tools, hasTools := fm.fields["tools"]
		list := toolList(tools)
		disallowed := toolList(fm.fields["disallowedTools"])
		if slices.Contains(readOnlyRoles, role) || slices.Contains(noLocalEditRoles, role) {
			if !hasTools {
				t.Errorf("%s: read-only role must list tools (an absent list inherits Edit/Write)", role)
			}
			for _, w := range writeTools {
				if slices.Contains(list, w) {
					t.Errorf("%s: read-only role lists write tool %s", role, w)
				}
			}
			if !slices.Contains(list, "Read") {
				t.Errorf("%s: tools %q lack Read", role, list)
			}
		} else {
			if hasTools && (!slices.Contains(list, "Edit") || !slices.Contains(list, "Write")) {
				t.Errorf("%s: write role tools %q lack Edit/Write", role, list)
			}
			for _, w := range []string{"Edit", "Write"} {
				if slices.Contains(disallowed, w) {
					t.Errorf("%s: write role disallows %s", role, w)
				}
			}
			// Nothing in a write role's brief needs notebooks.
			if slices.Contains(list, "NotebookEdit") || (!hasTools && !slices.Contains(disallowed, "NotebookEdit") && role != "implementer") {
				t.Errorf("%s: may edit notebooks (tools %q, disallowed %q)", role, list, disallowed)
			}
		}
		if slices.Contains(noLocalEditRoles, role) && !slices.Contains(list, "Bash") {
			t.Errorf("%s: tools %q lack Bash", role, list)
		}
		// Roles never fan out further: the orchestrator owns the team and
		// the per-session concurrency cap.
		for _, a := range []string{"Agent", "Task"} {
			if slices.Contains(list, a) {
				t.Errorf("%s: tools list %s", role, a)
			}
		}
		if !hasTools && !slices.Contains(disallowed, "Agent") {
			t.Errorf("%s: inherits all tools but does not disallow Agent", role)
		}

		// Every prompt follows the shared contract: self-contained brief,
		// language of the brief, and the four-part final report.
		body := fm.body
		for _, s := range []string{
			"The brief is all you know",
			"language of the brief",
			"## Output format",
			"## Summary",
			"## Verification",
			"## Open issues",
		} {
			if !strings.Contains(body, s) {
				t.Errorf("%s: prompt lacks %q", role, s)
			}
		}
		if !strings.Contains(body, "## Changes") && !strings.Contains(body, "## Findings") && !strings.Contains(body, "## Plan") {
			t.Errorf("%s: prompt has no Changes/Findings/Plan section", role)
		}
	}
}

// TestAgentPromptsRoleRules checks the role-specific rules the plan requires.
func TestAgentPromptsRoleRules(t *testing.T) {
	dir := installed(t)
	read := func(role string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, "agents", role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for role, musts := range map[string][]string{
		"remote-ops": {"Read-only first", "rm -rf", "mkfs", "reboot", "shutdown", "write memory", "commit", "explicitly authorizes", "exact command",
			"adhoc exec", "--json", "err_class", "guard", "Never try to get around it", "risk = \"critical\"", "hosts.toml", "SSH window"},
		"reviewer":    {"refute", "evidence", "PASS", "FAIL", "file:line"},
		"git-steward": {"Never force-push", "--force-with-lease", "plain git", "any git server", "--no-verify"},
		"reporter":    {"self-contained", "inline CSS", "Markdown", "Never invent"},
		"tester":      {"Never change production code", "deterministic"},
		"implementer": {"Never weaken", "Do not commit"},
		"planner":     {"never create, edit or delete files", "adhoc:implementer"},
	} {
		body := read(role)
		for _, s := range musts {
			if !strings.Contains(body, s) {
				t.Errorf("%s: prompt lacks %q", role, s)
			}
		}
	}
	// The planner assigns every other role by its namespaced name.
	planner := read("planner")
	for _, r := range orchestrate.Roles() {
		if r != orchestrate.Namespace+":planner" && !strings.Contains(planner, r) {
			t.Errorf("planner: role list lacks %s", r)
		}
	}
}

// TestAgentsInheritModel guards Review Focus 5: a gateway may not serve the
// haiku/sonnet/opus aliases, so no role may pin a model.
func TestAgentsInheritModel(t *testing.T) {
	ents, err := files.ReadDir(filesRoot + "/agents")
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) == 0 {
		t.Fatal("no embedded agents")
	}
	for _, e := range ents {
		b, err := files.ReadFile(filesRoot + "/agents/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		fm := parseFrontmatter(t, e.Name(), string(b))
		if m, ok := fm.fields["model"]; !ok || m != "inherit" {
			t.Errorf("%s: model = %q (present %v), want inherit", e.Name(), m, ok)
		}
	}
}

func TestSkillInstalled(t *testing.T) {
	dir := installed(t)
	b, err := os.ReadFile(filepath.Join(dir, "skills", "orchestrate", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	fm := parseFrontmatter(t, "SKILL.md", string(b))
	for _, k := range fm.keys {
		if !slices.Contains(skillKeys, k) {
			t.Errorf("SKILL.md: frontmatter key %q not allowed (want one of %q)", k, skillKeys)
		}
	}
	if fm.fields["name"] != "orchestrate" {
		t.Errorf("SKILL.md: name %q, want orchestrate (command /adhoc:orchestrate)", fm.fields["name"])
	}
	if d := fm.fields["description"]; !strings.Contains(d, "/adhoc:orchestrate") {
		t.Errorf("SKILL.md: description %q does not mention /adhoc:orchestrate", d)
	}
	// Manual only: with orchestration off the model must not pull the
	// protocol in on its own.
	if fm.fields["disable-model-invocation"] != "true" {
		t.Errorf("SKILL.md: disable-model-invocation = %q, want true", fm.fields["disable-model-invocation"])
	}
	if !strings.Contains(fm.body, "$ARGUMENTS") {
		t.Error("SKILL.md: body does not take the task via $ARGUMENTS")
	}

	// The skill carries the same protocol as the injected context (its first
	// line, which says the mode is on, is replaced by the skill's own).
	proto := orchestrate.Protocol(orchestrate.DefaultMaxParallel, "")
	_, steps, _ := strings.Cut(proto, "\n")
	if !strings.Contains(fm.body, steps) {
		t.Errorf("SKILL.md body does not contain the protocol verbatim:\n%s\n--- want contained\n%s", fm.body, steps)
	}
	if strings.Contains(fm.body, "{{") {
		t.Error("SKILL.md: unsubstituted placeholder")
	}
	// With orchestration on, the injected protocol (configured
	// max_parallel, protocol_file) wins over the built-in copy.
	if !strings.Contains(fm.body, "already holds the [adhoc] orchestration protocol") {
		t.Error("SKILL.md does not defer to the injected protocol")
	}
}

// TestRemoteOpsSkill: the remote-ops skill (plan v0.7 Task 4) teaches the
// adhoc exec --json workflow, host groups, read-only first and the guard,
// and stays model-invocable so claude picks it up for remote work.
func TestRemoteOpsSkill(t *testing.T) {
	dir := installed(t)
	b, err := os.ReadFile(filepath.Join(dir, "skills", "remote-ops", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	fm := parseFrontmatter(t, "remote-ops/SKILL.md", string(b))
	for _, k := range fm.keys {
		if !slices.Contains(skillKeys, k) {
			t.Errorf("remote-ops SKILL.md: frontmatter key %q not allowed (want one of %q)", k, skillKeys)
		}
	}
	if fm.fields["name"] != "remote-ops" {
		t.Errorf("name %q, want remote-ops (command /adhoc:remote-ops)", fm.fields["name"])
	}
	if d := fm.fields["description"]; len(d) < 60 || len(d) > 400 || !strings.Contains(d, "adhoc exec --json") || !strings.Contains(d, "Use when") {
		t.Errorf("description %q: want 60-400 bytes naming adhoc exec --json and when to use it", d)
	}
	if v, ok := fm.fields["disable-model-invocation"]; ok && v != "false" {
		t.Errorf("disable-model-invocation = %q: the model must be able to load the skill", v)
	}
	for _, s := range []string{
		"adhoc exec", "--json", "-g", "-H", "-t", "err_class", "exit_code", "truncated", // exec
		"hosts.toml", "group", "vendor", "risk", "critical", // inventory
		"$ADHOC_HOSTS", "$ADHOC_HOME/config/hosts.toml", "$ADHOC_SSH_CONFIG", // the active inventory, not the defaults (field demo remote I2)
		"Read-only first", "explicitly authorized", "rollback", // workflow
		"guard", "asked to confirm", "denied", "Never work around it", // guard
		"SSH window", "BatchMode", "$ARGUMENTS",
	} {
		if !strings.Contains(fm.body, s) {
			t.Errorf("remote-ops SKILL.md lacks %q", s)
		}
	}
}
