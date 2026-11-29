// Package flow is adhoc's deterministic multi-agent flow engine (spec
// §6.6(b), plan v0.8): a planner `claude -p` call returns a TaskPlan, the
// plan is validated and ordered by its dependencies, headless workers run
// each task as soon as its dependencies are done (schedule.go), and their
// results are classified from the exit code and the stream-json result
// event.
//
// This file holds the plan schema, validation and topological ordering.
package flow

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/orchestrate"
)

// Task kinds (builder-check Q5): read tasks run in the base checkout in
// parallel; write tasks run in their own worktree and are integrated.
const (
	KindRead  = "read"
	KindWrite = "write"
)

// MaxTasks is the largest plan Validate accepts.
const MaxTasks = 30

// MaxIDLen bounds a task id: ids become branch names
// (adhoc/flow-<flow>/<task>), worktree directories and tmux-visible labels.
const MaxIDLen = 48

// idPattern is a kebab-case task id: lowercase letters and digits in
// groups joined by single dashes.
const idPattern = `^[a-z0-9]+(-[a-z0-9]+)*$`

var idRE = regexp.MustCompile(idPattern)

// Plan is the planner's TaskPlan (the `structured_output` of the planner
// call).
type Plan struct {
	Tasks []Task `json:"tasks"`
	Notes string `json:"notes"`
}

// Task is one unit of work in a Plan.
type Task struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Role       string   `json:"role"`
	Kind       string   `json:"kind"`
	Deps       []string `json:"deps"`
	Brief      string   `json:"brief"`
	Acceptance string   `json:"acceptance"`
	Files      []string `json:"files"`
}

// ParsePlan decodes a TaskPlan JSON object (the planner result's
// structured_output). Unknown fields are ignored; call Validate on the
// result before using it.
func ParsePlan(data []byte) (Plan, error) {
	var p Plan
	if len(strings.TrimSpace(string(data))) == 0 {
		return p, errors.New("empty plan")
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return Plan{}, fmt.Errorf("plan is not a TaskPlan JSON object: %w", err)
	}
	return p, nil
}

// CanonicalRole returns the bare role name for a role given either bare
// ("implementer") or namespaced as a plugin agent ("adhoc:implementer").
// Config profiles ([roles.<role>]) and the journal use the bare form.
func CanonicalRole(role string) string {
	return strings.TrimPrefix(role, orchestrate.Namespace+":")
}

// PlanSchema returns the TaskPlan JSON Schema passed to the planner with
// `--json-schema`. Claude Code exposes it as the synthetic StructuredOutput
// tool and puts the object in the result's structured_output field.
//
// The role enum lists the bare role names (orchestrate.RoleNames(), the
// stems of orchestrate.Roles()); Validate accepts either form.
func PlanSchema() string {
	str := func(desc string) map[string]any {
		return map[string]any{"type": "string", "description": desc}
	}
	strList := func(desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
	}
	task := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"id", "title", "role", "kind", "deps", "brief", "acceptance", "files"},
		"properties": map[string]any{
			"id": map[string]any{
				"type":        "string",
				"pattern":     idPattern,
				"maxLength":   MaxIDLen,
				"description": "unique kebab-case task id, e.g. add-readme-usage",
			},
			"title": str("short human-readable title"),
			"role": map[string]any{
				"type":        "string",
				"enum":        orchestrate.RoleNames(),
				"description": "the role agent that performs the task",
			},
			"kind": map[string]any{
				"type":        "string",
				"enum":        []string{KindRead, KindWrite},
				"description": "read: only inspects the repository; write: changes files",
			},
			"deps":       strList("ids of tasks that must finish before this one starts"),
			"brief":      str("self-contained instructions for the worker"),
			"acceptance": str("how a reviewer can tell the task is done"),
			"files":      strList("repository-relative paths the task changes; required for write tasks"),
		},
	}
	schema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"tasks", "notes"},
		"properties": map[string]any{
			"tasks": map[string]any{
				"type":     "array",
				"minItems": 1,
				"maxItems": MaxTasks,
				"items":    task,
			},
			"notes": str("assumptions and anything the integrator should know"),
		},
	}
	b, err := json.Marshal(schema)
	if err != nil {
		panic(err) // static data: cannot fail
	}
	return string(b)
}

// Validate checks a plan against the TaskPlan rules: 1..MaxTasks tasks,
// unique kebab-case ids, a known role (roles may be bare or namespaced, as
// orchestrate.Roles() returns), kind read|write, a title and brief, deps
// that exist and form no cycle, and write tasks that name the
// repository-relative files they change. It returns every problem found,
// in plan order, so the messages can be sent back to the planner in one
// repair prompt; nil means valid.
func Validate(p Plan, roles []string) []error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	switch n := len(p.Tasks); {
	case n == 0:
		add("plan has no tasks")
	case n > MaxTasks:
		add("plan has %d tasks; at most %d are allowed", n, MaxTasks)
	}

	known := make(map[string]bool, len(roles))
	for _, r := range roles {
		known[CanonicalRole(r)] = true
	}

	ids := make(map[string]bool, len(p.Tasks))
	for i, t := range p.Tasks {
		name := taskName(i, t)
		switch {
		case t.ID == "":
			add("%s: id is empty", name)
		case len(t.ID) > MaxIDLen:
			add("%s: id is longer than %d characters", name, MaxIDLen)
		case !idRE.MatchString(t.ID):
			add("%s: id must be kebab-case (lowercase letters, digits and single dashes)", name)
		case ids[t.ID]:
			add("%s: duplicate id", name)
		}
		if t.ID != "" {
			ids[t.ID] = true
		}
		if strings.TrimSpace(t.Title) == "" {
			add("%s: title is empty", name)
		}
		if !known[CanonicalRole(t.Role)] {
			add("%s: unknown role %q (want one of %s)", name, t.Role, strings.Join(bareRoles(roles), ", "))
		}
		if t.Kind != KindRead && t.Kind != KindWrite {
			add("%s: kind %q must be %q or %q", name, t.Kind, KindRead, KindWrite)
		}
		if strings.TrimSpace(t.Brief) == "" {
			add("%s: brief is empty", name)
		}
		if t.Kind == KindWrite && len(t.Files) == 0 {
			add("%s: write task must list the files it changes", name)
		}
		for _, f := range t.Files {
			if msg := checkFile(f); msg != "" {
				add("%s: file %q %s", name, f, msg)
			}
		}
	}

	depsOK := true
	for i, t := range p.Tasks {
		name := taskName(i, t)
		seen := make(map[string]bool, len(t.Deps))
		for _, d := range t.Deps {
			switch {
			case d == t.ID:
				add("%s: depends on itself", name)
				depsOK = false
			case !ids[d]:
				add("%s: unknown dependency %q", name, d)
				depsOK = false
			case seen[d]:
				add("%s: dependency %q is listed twice", name, d)
			}
			seen[d] = true
		}
	}
	// A cycle is only meaningful once ids are unique and deps resolve.
	if depsOK && len(ids) == len(p.Tasks) {
		if cyc := findCycle(p); cyc != nil {
			add("dependency cycle: %s", strings.Join(cyc, " -> "))
		}
	}
	return errs
}

// Order groups task ids into topological levels: every task's deps are in
// earlier levels, and the tasks of one level can run in parallel. Within a
// level ids keep their plan order. It fails on duplicate ids, unknown deps
// and cycles.
func Order(p Plan) ([][]string, error) {
	index := make(map[string]int, len(p.Tasks))
	for i, t := range p.Tasks {
		if _, dup := index[t.ID]; dup {
			return nil, fmt.Errorf("duplicate task id %q", t.ID)
		}
		index[t.ID] = i
	}
	indeg := make([]int, len(p.Tasks))
	dependents := make([][]int, len(p.Tasks))
	for i, t := range p.Tasks {
		seen := make(map[string]bool, len(t.Deps))
		for _, d := range t.Deps {
			j, ok := index[d]
			if !ok {
				return nil, fmt.Errorf("task %q: unknown dependency %q", t.ID, d)
			}
			if seen[d] {
				continue
			}
			seen[d] = true
			indeg[i]++
			dependents[j] = append(dependents[j], i)
		}
	}

	var levels [][]string
	var cur []int
	for i := range p.Tasks {
		if indeg[i] == 0 {
			cur = append(cur, i)
		}
	}
	done := 0
	for len(cur) > 0 {
		level := make([]string, len(cur))
		var next []int
		for k, i := range cur {
			level[k] = p.Tasks[i].ID
			for _, j := range dependents[i] {
				indeg[j]--
				if indeg[j] == 0 {
					next = append(next, j)
				}
			}
		}
		slices.Sort(next) // plan order within a level
		levels = append(levels, level)
		done += len(cur)
		cur = next
	}
	if done != len(p.Tasks) {
		if cyc := findCycle(p); cyc != nil {
			return nil, fmt.Errorf("dependency cycle: %s", strings.Join(cyc, " -> "))
		}
		return nil, errors.New("dependency cycle")
	}
	return levels, nil
}

// Find returns the task with the given id.
func (p Plan) Find(id string) (Task, bool) {
	for _, t := range p.Tasks {
		if t.ID == id {
			return t, true
		}
	}
	return Task{}, false
}

// findCycle returns one dependency cycle as a closed path of ids
// ("a", "b", "a"), or nil. Unknown deps are ignored.
func findCycle(p Plan) []string {
	deps := make(map[string][]string, len(p.Tasks))
	for _, t := range p.Tasks {
		deps[t.ID] = t.Deps
	}
	const (
		white = iota
		grey
		black
	)
	color := make(map[string]int, len(p.Tasks))
	var stack []string
	var cycle []string
	var visit func(id string) bool
	visit = func(id string) bool {
		color[id] = grey
		stack = append(stack, id)
		for _, d := range deps[id] {
			if _, ok := deps[d]; !ok {
				continue
			}
			switch color[d] {
			case grey:
				start := slices.Index(stack, d)
				cycle = append(slices.Clone(stack[start:]), d)
				return true
			case white:
				if visit(d) {
					return true
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[id] = black
		return false
	}
	for _, t := range p.Tasks {
		if color[t.ID] == white && visit(t.ID) {
			return cycle
		}
	}
	return nil
}

// checkFile returns why f is not an acceptable repository-relative path,
// or "" when it is.
func checkFile(f string) string {
	switch {
	case strings.TrimSpace(f) == "":
		return "is empty"
	case strings.ContainsRune(f, 0):
		return "contains a NUL byte"
	case strings.HasPrefix(f, "/") || strings.HasPrefix(f, "~"):
		return "must be relative to the repository root"
	}
	c := path.Clean(strings.ReplaceAll(f, `\`, "/"))
	if c == ".." || strings.HasPrefix(c, "../") {
		return "must stay inside the repository"
	}
	return ""
}

func taskName(i int, t Task) string {
	if t.ID == "" {
		return fmt.Sprintf("task #%d", i+1)
	}
	return fmt.Sprintf("task %q", t.ID)
}

func bareRoles(roles []string) []string {
	out := make([]string, len(roles))
	for i, r := range roles {
		out[i] = CanonicalRole(r)
	}
	return out
}
