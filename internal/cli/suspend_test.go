package cli

import (
	"reflect"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

func TestCmdSuspend(t *testing.T) {
	ta := newTestApp(t)

	// Names: one line per session, exit 0.
	ta.d.results = map[string]any{rpc.MethodSessionSuspend: rpc.SuspendResult{Suspended: []string{"a"}, Already: []string{"b"}}}
	if code := ta.exec("suspend", "a", "b"); code != 0 {
		t.Fatalf("suspend a b: exit %d, stderr %q", code, ta.errb)
	}
	if got, want := ta.d.taken(), []string{`session.suspend {"ids":["a","b"]}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	if got, want := ta.out.String(), "suspended a\nalready suspended b\n"; got != want {
		t.Errorf("stdout %q, want %q", got, want)
	}

	// --idle.
	ta.d.results[rpc.MethodSessionSuspend] = rpc.SuspendResult{Suspended: []string{"x", "y"}}
	if code := ta.exec("suspend", "--idle"); code != 0 {
		t.Fatalf("suspend --idle: exit %d, stderr %q", code, ta.errb)
	}
	if got, want := ta.d.taken(), []string{`session.suspend {"idle":true}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	if got := ta.out.String(); got != "suspended x\nsuspended y\n" {
		t.Errorf("stdout %q", got)
	}
	ta.d.results[rpc.MethodSessionSuspend] = rpc.SuspendResult{}
	if code := ta.exec("suspend", "--idle"); code != 0 || !strings.HasPrefix(ta.out.String(), "no idle session to suspend") {
		t.Errorf("suspend --idle with nothing to do: exit %d, stdout %q", code, ta.out)
	}
	ta.d.taken()

	// A refusal: its reason on stderr (control characters stripped), exit 1.
	ta.d.results[rpc.MethodSessionSuspend] = rpc.SuspendResult{
		Suspended: []string{"a"},
		Refused:   []rpc.SuspendRefusal{{ID: "x", Name: "busy", Reason: "session \"busy\" is working;\x1b[31m only an idle session can be suspended"}},
	}
	if code := ta.exec("suspend", "a", "busy"); code != 1 {
		t.Errorf("suspend with a refusal: exit %d, want 1", code)
	}
	if got := ta.out.String(); got != "suspended a\n" {
		t.Errorf("stdout %q", got)
	}
	if got, want := ta.errb.String(), "adhoc: session \"busy\" is working;^[[31m only an idle session can be suspended\n"; got != want {
		t.Errorf("stderr %q, want %q", got, want)
	}
	ta.d.taken()

	// Usage errors send nothing.
	for _, c := range []struct {
		args []string
		msg  string
	}{
		{[]string{"suspend"}, "suspend: want <id|name>... or --idle"},
		{[]string{"suspend", "--idle", "a"}, "suspend: give session names or --idle, not both"},
		{[]string{"suspend", "a", "--idle"}, "suspend: give session names or --idle, not both"},
		{[]string{"suspend", "--bogus"}, "flag provided but not defined"},
	} {
		if code := ta.exec(c.args...); code != 2 || !strings.Contains(ta.errb.String(), c.msg) {
			t.Errorf("%q: exit %d, stderr %q; want 2 and %q", c.args, code, ta.errb, c.msg)
		}
	}
	if got := ta.d.taken(); len(got) != 0 {
		t.Errorf("usage errors sent %q", got)
	}
}
