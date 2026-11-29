package tmux

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func newControl(t *testing.T, c *Client) *Control {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctl, err := c.Control(ctx, DefaultSession)
	if err != nil {
		t.Fatalf("Control: %v", err)
	}
	t.Cleanup(func() { ctl.Close() })
	return ctl
}

func TestControlCommandAndLayoutEvent(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	ctl := newControl(t, c)
	ctx := context.Background()

	out, err := ctl.Command(ctx, "display -p '#{session_name}'")
	if err != nil {
		t.Fatal(err)
	}
	if out != DefaultSession {
		t.Fatalf("display = %q, want %q", out, DefaultSession)
	}

	win := mustRun(t, c, "display", "-p", "-t", "=adhoc:", "#{window_id}")
	if _, err := ctl.Command(ctx, "split-window -d -t "+win+" 'sleep 1000'"); err != nil {
		t.Fatal(err)
	}
	timeout := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-ctl.Events():
			if !ok {
				t.Fatal("events closed")
			}
			if ev.Kind == EventLayoutChange && len(ev.Args) > 0 && ev.Args[0] == win {
				return
			}
		case <-timeout:
			t.Fatal("no layout-change event within 2s")
		}
	}
}

func TestControlDoesNotResizeWindows(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	newControl(t, c)
	if got := mustRun(t, c, "display", "-p", "-t", "=adhoc:", "#{window_width}x#{window_height}"); got != "120x40" {
		t.Fatalf("window size %s after control attach, want 120x40", got)
	}
}

func TestControlErrorAndPercentOutput(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	ctl := newControl(t, c)
	ctx := context.Background()

	if _, err := ctl.Command(ctx, "bogus-command"); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("bogus-command err = %v", err)
	}
	// Reply lines may start with '%' (pane ids) and must not be taken for
	// notifications or the end of the block.
	out, err := ctl.Command(ctx, "list-panes -a -F '#{pane_id}|#{window_id}'")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "%") || !strings.Contains(out, "|@") {
		t.Fatalf("list-panes = %q", out)
	}
	// The connection is still in sync after the error.
	if out, err := ctl.Command(ctx, "display -p ok"); err != nil || out != "ok" {
		t.Fatalf("display after error = %q, %v", out, err)
	}
	if _, err := ctl.Command(ctx, "display -p a\ndisplay -p b"); err == nil {
		t.Fatal("multi-line command accepted")
	}
	// A command list gets one reply block per command, which would pair the
	// second block with the next caller.
	if _, err := ctl.Command(ctx, "display -p first ; display -p second"); err == nil {
		t.Fatal("command list accepted")
	}
	if out, err := ctl.Command(ctx, `display -p a\;b`); err != nil || out != "a;b" {
		t.Fatalf("escaped ';' = %q, %v", out, err)
	}
	if out, err := ctl.Command(ctx, "display -p third"); err != nil || out != "third" {
		t.Fatalf("reply pairing out of sync: %q, %v", out, err)
	}
}

func TestControlConcurrentCommands(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	ctl := newControl(t, c)
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			want := "v" + strings.Repeat("x", i)
			out, err := ctl.Command(context.Background(), "display -p "+want)
			if err == nil && out != want {
				err = &mismatch{want, out}
			}
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

type mismatch struct{ want, got string }

func (m *mismatch) Error() string { return "got " + m.got + ", want " + m.want }

func TestControlEventsCloseOnServerExit(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	ctl := newControl(t, c)
	mustRun(t, c, "kill-server")
	timeout := time.After(3 * time.Second)
	sawExit := false
	for {
		select {
		case ev, ok := <-ctl.Events():
			if !ok {
				if !sawExit {
					t.Log("events closed without an exit event")
				}
				if _, err := ctl.Command(context.Background(), "display -p x"); err == nil {
					t.Fatal("Command succeeded after exit")
				}
				return
			}
			if ev.Kind == EventExit {
				sawExit = true
			}
		case <-timeout:
			t.Fatal("events not closed after kill-server")
		}
	}
}

func TestControlCloseClosesEvents(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	ctl := newControl(t, c)
	if err := ctl.Close(); err != nil {
		t.Fatal(err)
	}
	ctl.Close() // idempotent
	timeout := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-ctl.Events():
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("events not closed after Close")
		}
	}
}

func TestControlMissingSession(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if ctl, err := c.Control(ctx, "nosuch"); err == nil {
		ctl.Close()
		t.Fatal("attach to a missing session succeeded")
	}
}

func TestParseEvent(t *testing.T) {
	cases := []struct {
		line string
		want Event
	}{
		{"%layout-change @1 d47e,169x49,0,0,1 d47e,169x49,0,0,1 ",
			Event{EventLayoutChange, []string{"@1", "d47e,169x49,0,0,1", "d47e,169x49,0,0,1"}}},
		{"%window-add @29", Event{EventWindowAdd, []string{"@29"}}},
		{"%subscription-changed titles $0 @29 4 %30 : ✳ working title",
			Event{EventSubscriptionChanged, []string{"titles", "$0", "@29", "4", "%30", "✳ working title"}}},
		{"%subscription-changed opt $0 @0 0 %0 : ",
			Event{EventSubscriptionChanged, []string{"opt", "$0", "@0", "0", "%0", ""}}},
		{"%exit", Event{EventExit, []string{}}},
	}
	for _, tc := range cases {
		name, rest, _ := strings.Cut(tc.line, " ")
		got := parseEvent(name[1:], rest)
		if got.Kind != tc.want.Kind || !reflect.DeepEqual(append([]string{}, got.Args...), tc.want.Args) {
			t.Errorf("%q -> %#v, want %#v", tc.line, got, tc.want)
		}
	}
}

// TestControlRunQuoting: Control.Run delivers every argument as the same
// literal word Client.Run (argv) does, including the characters tmux's
// parser would otherwise act on; arguments it cannot carry are refused.
// ListPanes over control mode matches Client.ListPanes.
func TestControlRunQuoting(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	ctl := newControl(t, c)
	ctx := context.Background()
	pane := mustRun(t, c, "display", "-p", "-t", "=adhoc:", "#{pane_id}")
	values := []string{
		"plain", "", " lead and trail ", `it's "quoted"`, "''", `a\b\\c`, "$HOME ${HOME}", "~/x", "~",
		"#{pane_id} #[fg=red] ##", "{ brace }", "%if 1", "#comment", "리포트 · ⚙ ↯3", "\t tab", `\'`,
	}
	for _, v := range values {
		if _, err := ctl.Run(ctx, "set-option", "-p", "-t", pane, "@adhoc_q", v); err != nil {
			t.Fatalf("Run set-option %q: %v", v, err)
		}
		got, err := c.Run(ctx, "show-options", "-p", "-t", pane, "-v", "@adhoc_q")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Run(ctx, "set-option", "-p", "-t", pane, "@adhoc_ref", v); err != nil {
			t.Fatal(err)
		}
		want, err := c.Run(ctx, "show-options", "-p", "-t", pane, "-v", "@adhoc_ref")
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("value %q: control mode stored %q, argv stored %q", v, got, want)
		}
	}
	for _, bad := range []string{"a;b", "a\nb", "a\rb"} {
		if _, err := ctl.Run(ctx, "set-option", "-p", "-t", pane, "@adhoc_q", bad); err == nil {
			t.Errorf("Run accepted %q", bad)
		}
	}
	// Still in sync after the refusals.
	if out, err := ctl.Run(ctx, "display", "-p", "ok"); err != nil || out != "ok" {
		t.Fatalf("display after refusals = %q, %v", out, err)
	}
	viaCtl, err := ctl.ListPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	viaExec, err := c.ListPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(viaCtl, viaExec) {
		t.Errorf("ListPanes over control mode = %+v, exec = %+v", viaCtl, viaExec)
	}
}
