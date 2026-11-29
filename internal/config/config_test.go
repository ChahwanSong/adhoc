package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefaultConfig(t *testing.T) {
	c := Default()
	if c.UI.SidebarWidth != 34 {
		t.Errorf("SidebarWidth = %d", c.UI.SidebarWidth)
	}
	if c.UI.Theme != "tokyonight" {
		t.Errorf("Theme = %q", c.UI.Theme)
	}
	if c.UI.Icons != "unicode" {
		t.Errorf("Icons = %q", c.UI.Icons)
	}
	if c.Claude.DefaultProfile != "default" {
		t.Errorf("DefaultProfile = %q", c.Claude.DefaultProfile)
	}
	if c.Claude.Binary != "claude" {
		t.Errorf("Binary = %q", c.Claude.Binary)
	}
	if c.Claude.StaggerRestoreSeconds != 2 {
		t.Errorf("StaggerRestoreSeconds = %v", c.Claude.StaggerRestoreSeconds)
	}
	// The exact text is a plan v0.3 Global Constraint; tests elsewhere compare
	// against the constant, so pin it here.
	const planPrompt = "시스템 재시작으로 이전 프로세스가 중단되었습니다. 중단 직전에 하던 작업과 git status, 중간 산출물을 확인하고, " +
		"중단된 단계가 실제로 완료됐는지 검증한 뒤 이어서 진행하세요. 이미 완료된 단계는 반복하지 마세요."
	if c.Claude.ResumePrompt != planPrompt || DefaultResumePrompt != planPrompt {
		t.Errorf("ResumePrompt = %q, want the plan's text", c.Claude.ResumePrompt)
	}
	if c.Claude.Restore != RestoreActive {
		t.Errorf("Restore = %q, want %q", c.Claude.Restore, RestoreActive)
	}
	if !c.Notify.Bell || c.Notify.OSC777 || c.Notify.WindowsToast {
		t.Errorf("Notify = %+v", c.Notify)
	}
	if _, ok := c.Profiles["default"]; !ok {
		t.Error("profile default missing")
	}
	if p, ok := c.Profiles["orchestrator"]; !ok || !p.Orchestrate {
		t.Errorf("profile orchestrator = %+v, %v", p, ok)
	}
}

func TestDefaultIsIndependent(t *testing.T) {
	a := Default()
	a.Profiles["x"] = Profile{Model: "m"}
	if _, ok := Default().Profiles["x"]; ok {
		t.Fatal("Default shares its Profiles map")
	}
}

func TestLoadMergesFile(t *testing.T) {
	path := writeConfig(t, `
[ui]
sidebar_width = 40
group_by_status = true

[profiles.fast]
model = "haiku"
`)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.UI.SidebarWidth != 40 || !c.UI.GroupByStatus {
		t.Errorf("UI = %+v", c.UI)
	}
	if Default().UI.GroupByStatus {
		t.Error("group_by_status defaults to true")
	}
	d := Default()
	if c.UI.Theme != d.UI.Theme || c.UI.Icons != d.UI.Icons || c.Claude != d.Claude || c.Notify != d.Notify {
		t.Errorf("defaults not kept: %+v", c)
	}
	if got := c.Profile("fast").Model; got != "haiku" {
		t.Errorf("Profile(fast).Model = %q", got)
	}
	if !reflect.DeepEqual(c.Profile("nope"), c.Profile("default")) {
		t.Errorf("Profile(nope) = %+v, want default %+v", c.Profile("nope"), c.Profile("default"))
	}
	if !c.Profile("orchestrator").Orchestrate {
		t.Error("orchestrator profile lost")
	}
}

func TestLoadMergesIntoBuiltinProfile(t *testing.T) {
	path := writeConfig(t, `
[profiles.orchestrator]
model = "opus"
extra_args = ["--verbose"]

[env]
passthrough = ["CORP_*"]
`)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p := c.Profile("orchestrator")
	if p.Model != "opus" || !p.Orchestrate || !reflect.DeepEqual(p.ExtraArgs, []string{"--verbose"}) {
		t.Errorf("orchestrator = %+v", p)
	}
	if !reflect.DeepEqual(c.Env.Passthrough, []string{"CORP_*"}) {
		t.Errorf("Passthrough = %v", c.Env.Passthrough)
	}
}

func TestProfileFallsBackToConfiguredDefault(t *testing.T) {
	path := writeConfig(t, `
[claude]
default_profile = "fast"

[profiles.fast]
model = "haiku"
`)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Profile("nope").Model; got != "haiku" {
		t.Errorf("Profile(nope).Model = %q, want haiku", got)
	}
	if got := c.Profile("").Model; got != "haiku" {
		t.Errorf("Profile(\"\").Model = %q, want haiku", got)
	}
}

func TestLoadMissingFile(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "missing.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, Default()) {
		t.Errorf("got %+v, want Default()", c)
	}
}

func TestLoadInvalidWidth(t *testing.T) {
	c, err := Load(writeConfig(t, "[ui]\nsidebar_width = 5\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.UI.SidebarWidth != 20 {
		t.Errorf("SidebarWidth = %d, want 20", c.UI.SidebarWidth)
	}
}

func TestLoadNormalizes(t *testing.T) {
	c, err := Load(writeConfig(t, `
[claude]
binary = ""
stagger_restore_seconds = -1

[ui]
icons = "emoji"
theme = ""
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Claude.Binary != "claude" || c.Claude.StaggerRestoreSeconds != 0 || c.UI.Icons != "unicode" || c.UI.Theme != "tokyonight" {
		t.Errorf("not normalized: %+v %+v", c.Claude, c.UI)
	}
}

func TestLoadRestorePolicy(t *testing.T) {
	for in, want := range map[string]string{
		"active": RestoreActive, "all": RestoreAll, "none": RestoreNone,
		" ALL ": RestoreAll, "lazy": RestoreActive, "": RestoreActive,
	} {
		c, err := Load(writeConfig(t, fmt.Sprintf("[claude]\nrestore = %q\nresume_prompt = \"\"\n", in)))
		if err != nil {
			t.Fatal(err)
		}
		if c.Claude.Restore != want {
			t.Errorf("restore = %q -> %q, want %q", in, c.Claude.Restore, want)
		}
		// An empty resume prompt is kept: interrupted sessions then resume
		// without one.
		if c.Claude.ResumePrompt != "" {
			t.Errorf("resume_prompt \"\" -> %q", c.Claude.ResumePrompt)
		}
	}
}

// TestLoadKeys covers the [keys] table: strings and string arrays are kept
// (actions lower-cased), other types are skipped with a warning instead of
// failing the whole file, and no table means nil (all defaults).
func TestLoadKeys(t *testing.T) {
	c, err := Load(writeConfig(t, `
[ui]
theme = " Catppuccin "

[keys]
next = "M-l"
Help = ["M-/", " M-? "]
grid = ""
zoom = 3
detach = ["M-q", 1]
`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"next": "M-l", "help": "M-/ M-?", "grid": ""}
	if !reflect.DeepEqual(c.Keys, want) {
		t.Errorf("Keys = %#v, want %#v", c.Keys, want)
	}
	if len(c.Warnings) != 2 || !strings.Contains(c.Warnings[0], "[keys] detach") || !strings.Contains(c.Warnings[1], "[keys] zoom") {
		t.Errorf("Warnings = %q", c.Warnings)
	}
	if c.UI.Theme != "catppuccin" {
		t.Errorf("Theme = %q, want catppuccin", c.UI.Theme)
	}

	c, err = Load(writeConfig(t, "[ui]\nicons = \"ascii\"\n"))
	if err != nil || c.Keys != nil || c.Warnings != nil || Default().Keys != nil {
		t.Errorf("no [keys]: Keys = %#v, Warnings = %q, err = %v", c.Keys, c.Warnings, err)
	}
}

func TestLoadInvalidTOML(t *testing.T) {
	if _, err := Load(writeConfig(t, "[ui\nsidebar_width = ")); err == nil {
		t.Fatal("expected parse error")
	}
	if _, err := Load(writeConfig(t, "[ui]\nsidebar_width = \"wide\"\n")); err == nil {
		t.Fatal("expected type error")
	}
}

// TestLoadOrchestration covers [orchestration] and the profile
// max_subagents field (v0.5): defaults, a relative protocol_file resolved
// against config.toml's directory, "~/" against the home directory, and a
// non-positive max_parallel normalized to the default.
func TestLoadOrchestration(t *testing.T) {
	d := Default()
	if d.Orchestration.MaxParallel != DefaultMaxParallel || DefaultMaxParallel != 6 || d.Orchestration.ProtocolFile != "" {
		t.Errorf("default orchestration = %+v", d.Orchestration)
	}
	path := writeConfig(t, `
[orchestration]
protocol_file = "prompts/orch.txt"
max_parallel = 3

[profiles.orchestrator]
max_subagents = 4

[profiles.wide]
max_subagents = -1
`)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(filepath.Dir(path), "prompts", "orch.txt"); c.Orchestration.ProtocolFile != want {
		t.Errorf("ProtocolFile = %q, want %q", c.Orchestration.ProtocolFile, want)
	}
	if c.Orchestration.MaxParallel != 3 {
		t.Errorf("MaxParallel = %d, want 3", c.Orchestration.MaxParallel)
	}
	if p := c.Profile("orchestrator"); !p.Orchestrate || p.MaxSubagents != 4 || p.SubagentLimit() != 4 {
		t.Errorf("orchestrator = %+v (limit %d)", p, p.SubagentLimit())
	}
	if got := c.Profile("wide").SubagentLimit(); got != -1 {
		t.Errorf("wide SubagentLimit = %d, want -1 (unset)", got)
	}
	if got := c.Profile("default").SubagentLimit(); got != DefaultMaxSubagents || DefaultMaxSubagents != 10 {
		t.Errorf("default SubagentLimit = %d, want %d", got, DefaultMaxSubagents)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	c, err = Load(writeConfig(t, "[orchestration]\nprotocol_file = \"~/orch.md\"\nmax_parallel = -2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Orchestration.ProtocolFile != filepath.Join(home, "orch.md") || c.Orchestration.MaxParallel != DefaultMaxParallel {
		t.Errorf("orchestration = %+v", c.Orchestration)
	}
	c, err = Load(writeConfig(t, "[orchestration]\nprotocol_file = \"/etc/../srv/orch.md\"\n"))
	if err != nil || c.Orchestration.ProtocolFile != "/srv/orch.md" {
		t.Errorf("absolute protocol_file = %q, %v", c.Orchestration.ProtocolFile, err)
	}
}

func TestLoadGitRemote(t *testing.T) {
	c, err := Load(writeConfig(t, `
[git]
remote = "company"
[git.remotes]
"/src/api" = "gerrit"
"/src/api/vendor" = "upstream"
`))
	if err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]string{
		"/src/web":                        "company",
		"/src/api":                        "gerrit",
		"/src/api/.adhoc/worktrees/fix-1": "gerrit",
		"/src/api/vendor/lib":             "upstream",
		"/src/apix":                       "company",
	} {
		if got := c.Git.RemoteFor(repo); got != want {
			t.Errorf("RemoteFor(%q) = %q, want %q", repo, got, want)
		}
	}
	if got := Default().Git.RemoteFor("/x"); got != "" {
		t.Errorf("default RemoteFor = %q, want \"\"", got)
	}
}
