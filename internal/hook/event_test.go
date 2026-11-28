package hook

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestEventJSONRoundTrip(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 123456789, time.UTC)
	ev := Event{
		Event: Stop, TS: now.UnixNano(), SID: "sid", Pane: "%3", ClaudePID: 42,
		SessionID: "cs", LastMessage: "안녕", BackgroundTasks: 2,
	}
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var back Event
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, ev) {
		t.Errorf("round trip = %+v, want %+v", back, ev)
	}
	if !back.Time().Equal(now) {
		t.Errorf("Time() = %v, want %v", back.Time(), now)
	}

	// Empty fields are omitted to keep spool lines small.
	b, _ = json.Marshal(Event{Event: Stop, TS: 1})
	if string(b) != `{"event":"Stop","ts":1}` {
		t.Errorf("minimal event JSON = %s", b)
	}
}

func TestIsAutomaticTurn(t *testing.T) {
	for _, tc := range []struct {
		ev   Event
		want bool
	}{
		{Event{Event: UserPromptSubmit, PromptHead: "<task-notification>\n<task-id>x"}, true},
		{Event{Event: UserPromptSubmit, PromptHead: "fix the bug"}, false},
		{Event{Event: Stop, PromptHead: "<task-notification>"}, false},
	} {
		if got := tc.ev.IsAutomaticTurn(); got != tc.want {
			t.Errorf("IsAutomaticTurn(%+v) = %v, want %v", tc.ev, got, tc.want)
		}
	}
}
