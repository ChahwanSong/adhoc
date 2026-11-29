package flow

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/orchestrate"
)

func validPlan() Plan {
	return Plan{
		Notes: "small plan",
		Tasks: []Task{
			{ID: "explore", Title: "Explore", Role: "explorer", Kind: KindRead, Brief: "look around", Acceptance: "notes"},
			{ID: "add-readme-usage", Title: "README usage", Role: "implementer", Kind: KindWrite, Deps: []string{"explore"}, Brief: "write usage", Acceptance: "README has Usage", Files: []string{"README.md"}},
			{ID: "add-func", Title: "add()", Role: "adhoc:implementer", Kind: KindWrite, Deps: []string{"explore"}, Brief: "write add", Acceptance: "tests pass", Files: []string{"add.sh", "add_test.sh"}},
			{ID: "review-all", Title: "Review", Role: "reviewer", Kind: KindRead, Deps: []string{"add-readme-usage", "add-func"}, Brief: "review", Acceptance: "verdict"},
		},
	}
}

func TestPlanValidation(t *testing.T) {
	roles := orchestrate.Roles()
	if errs := Validate(validPlan(), roles); errs != nil {
		t.Fatalf("valid plan rejected: %v", errs)
	}
	// Bare role lists work too.
	if errs := Validate(validPlan(), orchestrate.RoleNames()); errs != nil {
		t.Fatalf("valid plan rejected with bare roles: %v", errs)
	}

	many := Plan{}
	for i := range MaxTasks + 1 {
		many.Tasks = append(many.Tasks, Task{ID: fmt.Sprintf("t-%d", i), Title: "t", Role: "explorer", Kind: KindRead, Brief: "b"})
	}
	exactly := Plan{Tasks: many.Tasks[:MaxTasks]}

	cases := []struct {
		name string
		mod  func(p *Plan)
		plan *Plan
		want []string // substrings, one per expected error, in order
	}{
		{name: "empty", plan: &Plan{}, want: []string{"no tasks"}},
		{name: "too many", plan: &many, want: []string{"31 tasks; at most 30"}},
		{name: "exactly max", plan: &exactly, want: nil},
		{name: "duplicate id", mod: func(p *Plan) { p.Tasks[2].ID = "add-readme-usage"; p.Tasks[3].Deps = []string{"add-readme-usage"} }, want: []string{`task "add-readme-usage": duplicate id`}},
		{name: "not kebab", mod: func(p *Plan) { p.Tasks[0].ID = "Explore_It"; p.Tasks[1].Deps = nil; p.Tasks[2].Deps = nil }, want: []string{"kebab-case"}},
		{name: "trailing dash", mod: func(p *Plan) { p.Tasks[3].ID = "review-" }, want: []string{"kebab-case"}},
		{name: "empty id", mod: func(p *Plan) { p.Tasks[3].ID = "" }, want: []string{"task #4: id is empty"}},
		{name: "long id", mod: func(p *Plan) { p.Tasks[3].ID = strings.Repeat("a", MaxIDLen+1) }, want: []string{"longer than 48"}},
		{name: "unknown role", mod: func(p *Plan) { p.Tasks[1].Role = "wizard" }, want: []string{`unknown role "wizard"`}},
		{name: "other namespace", mod: func(p *Plan) { p.Tasks[1].Role = "other:implementer" }, want: []string{"unknown role"}},
		{name: "bad kind", mod: func(p *Plan) { p.Tasks[0].Kind = "edit" }, want: []string{`kind "edit"`}},
		{name: "empty title and brief", mod: func(p *Plan) { p.Tasks[0].Title = " "; p.Tasks[0].Brief = "" }, want: []string{"title is empty", "brief is empty"}},
		{name: "write without files", mod: func(p *Plan) { p.Tasks[1].Files = nil }, want: []string{`task "add-readme-usage": write task must list the files`}},
		{name: "absolute file", mod: func(p *Plan) { p.Tasks[1].Files = []string{"/etc/passwd"} }, want: []string{"relative to the repository root"}},
		{name: "escaping file", mod: func(p *Plan) { p.Tasks[1].Files = []string{"docs/../../x"} }, want: []string{"inside the repository"}},
		{name: "unknown dep", mod: func(p *Plan) { p.Tasks[3].Deps = []string{"nope"} }, want: []string{`unknown dependency "nope"`}},
		{name: "self dep", mod: func(p *Plan) { p.Tasks[0].Deps = []string{"explore"} }, want: []string{"depends on itself"}},
		{name: "dup dep", mod: func(p *Plan) { p.Tasks[3].Deps = []string{"add-func", "add-func"} }, want: []string{"listed twice"}},
		{name: "cycle", mod: func(p *Plan) { p.Tasks[0].Deps = []string{"review-all"} }, want: []string{"dependency cycle: explore -> review-all -> add-readme-usage -> explore"}},
		{name: "several", mod: func(p *Plan) { p.Tasks[0].Role = "x"; p.Tasks[2].Files = nil; p.Tasks[3].Deps = []string{"zzz"} }, want: []string{"unknown role", "write task", "unknown dependency"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var p Plan
			if tc.plan != nil {
				p = *tc.plan
			} else {
				p = validPlan()
				tc.mod(&p)
			}
			errs := Validate(p, roles)
			if len(errs) != len(tc.want) {
				t.Fatalf("got %d errors %v, want %d %q", len(errs), errs, len(tc.want), tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(errs[i].Error(), w) {
					t.Errorf("error %d = %q, want it to contain %q", i, errs[i], w)
				}
			}
		})
	}
}

func TestPlanSchema(t *testing.T) {
	var s struct {
		Type       string   `json:"type"`
		Required   []string `json:"required"`
		Properties struct {
			Tasks struct {
				Type     string `json:"type"`
				MaxItems int    `json:"maxItems"`
				Items    struct {
					Required   []string `json:"required"`
					Properties map[string]struct {
						Type    string   `json:"type"`
						Enum    []string `json:"enum"`
						Pattern string   `json:"pattern"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"tasks"`
			Notes struct {
				Type string `json:"type"`
			} `json:"notes"`
		} `json:"properties"`
	}
	raw := PlanSchema()
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("schema is not JSON: %v\n%s", err, raw)
	}
	if raw != PlanSchema() {
		t.Error("schema is not deterministic")
	}
	if s.Type != "object" || !slices.Equal(s.Required, []string{"tasks", "notes"}) || s.Properties.Notes.Type != "string" {
		t.Errorf("top level wrong: %+v", s)
	}
	tasks := s.Properties.Tasks
	if tasks.Type != "array" || tasks.MaxItems != MaxTasks {
		t.Errorf("tasks = %+v", tasks)
	}
	wantReq := []string{"id", "title", "role", "kind", "deps", "brief", "acceptance", "files"}
	if !slices.Equal(tasks.Items.Required, wantReq) {
		t.Errorf("required = %v, want %v", tasks.Items.Required, wantReq)
	}
	props := tasks.Items.Properties
	if len(props) != len(wantReq) {
		t.Errorf("properties = %v", props)
	}
	if !slices.Equal(props["role"].Enum, orchestrate.RoleNames()) {
		t.Errorf("role enum = %v", props["role"].Enum)
	}
	if !slices.Equal(props["kind"].Enum, []string{"read", "write"}) {
		t.Errorf("kind enum = %v", props["kind"].Enum)
	}
	if props["id"].Pattern != idPattern || props["deps"].Type != "array" || props["files"].Type != "array" {
		t.Errorf("id/deps/files = %+v %+v %+v", props["id"], props["deps"], props["files"])
	}
	// Every role in the enum validates.
	for _, r := range props["role"].Enum {
		p := Plan{Tasks: []Task{{ID: "a", Title: "a", Role: r, Kind: KindRead, Brief: "b"}}}
		if errs := Validate(p, orchestrate.Roles()); errs != nil {
			t.Errorf("role %q: %v", r, errs)
		}
	}
}

func TestParsePlan(t *testing.T) {
	want := validPlan()
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, want)
	}
	for _, bad := range []string{"", "  ", "[1,2]", `{"tasks": "x"}`, "not json"} {
		if _, err := ParsePlan([]byte(bad)); err == nil {
			t.Errorf("ParsePlan(%q) succeeded", bad)
		}
	}
	if _, ok := want.Find("add-func"); !ok {
		t.Error("Find(add-func) failed")
	}
	if _, ok := want.Find("nope"); ok {
		t.Error("Find(nope) succeeded")
	}
}

func TestOrderLevels(t *testing.T) {
	levels, err := Order(validPlan())
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"explore"}, {"add-readme-usage", "add-func"}, {"review-all"}}
	if !reflect.DeepEqual(levels, want) {
		t.Errorf("levels = %v, want %v", levels, want)
	}

	task := func(id string, deps ...string) Task { return Task{ID: id, Deps: deps} }
	cases := []struct {
		name    string
		tasks   []Task
		want    [][]string
		wantErr string
	}{
		{name: "empty", tasks: nil, want: nil},
		{name: "independent keep plan order", tasks: []Task{task("c"), task("a"), task("b")}, want: [][]string{{"c", "a", "b"}}},
		{name: "deps listed later", tasks: []Task{task("z", "y"), task("y", "x"), task("x"), task("w")}, want: [][]string{{"x", "w"}, {"y"}, {"z"}}},
		{name: "plan order inside level", tasks: []Task{task("root"), task("d", "root"), task("e"), task("c", "e"), task("b", "root")}, want: [][]string{{"root", "e"}, {"d", "c", "b"}}},
		{name: "duplicate dep counted once", tasks: []Task{task("a"), task("b", "a", "a")}, want: [][]string{{"a"}, {"b"}}},
		{name: "cycle", tasks: []Task{task("a", "c"), task("b", "a"), task("c", "b"), task("d")}, wantErr: "dependency cycle: a -> c -> b -> a"},
		{name: "self", tasks: []Task{task("a", "a")}, wantErr: "dependency cycle: a -> a"},
		{name: "unknown dep", tasks: []Task{task("a", "x")}, wantErr: `unknown dependency "x"`},
		{name: "duplicate id", tasks: []Task{task("a"), task("a")}, wantErr: `duplicate task id "a"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Order(Plan{Tasks: tc.tasks})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("levels = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRealPlannerOutput feeds a recorded real planner result (claude 2.1.332,
// haiku, `--output-format json --json-schema PlanSchema()`, goal "README에
// 사용법을 추가하고 add.sh에 두 수를 더하는 함수와 테스트를 작성해") through
// the whole planning path.
func TestRealPlannerOutput(t *testing.T) {
	b, err := os.ReadFile("testdata/planner-result.json")
	if err != nil {
		t.Fatal(err)
	}
	r := Classify(0, b, "")
	if !r.OK || r.Structured == nil {
		t.Fatalf("planner result = %+v", r)
	}
	p, err := ParsePlan(r.Structured)
	if err != nil {
		t.Fatal(err)
	}
	if errs := Validate(p, orchestrate.Roles()); errs != nil {
		t.Fatalf("real plan invalid: %v", errs)
	}
	levels, err := Order(p)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"add-function"}, {"add-tests", "readme-usage"}, {"review-all"}}
	if !reflect.DeepEqual(levels, want) {
		t.Errorf("levels = %v, want %v", levels, want)
	}
	var writes int
	for _, task := range p.Tasks {
		if task.Kind == KindWrite {
			writes++
		}
	}
	if writes != 3 {
		t.Errorf("write tasks = %d, want 3", writes)
	}
}

func TestCanonicalRole(t *testing.T) {
	for in, want := range map[string]string{"adhoc:tester": "tester", "tester": "tester", "x:tester": "x:tester", "": ""} {
		if got := CanonicalRole(in); got != want {
			t.Errorf("CanonicalRole(%q) = %q, want %q", in, got, want)
		}
	}
}
