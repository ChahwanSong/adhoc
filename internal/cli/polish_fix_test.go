package cli

import (
	"testing"

	"github.com/ChahwanSong/adhoc/internal/flow"
)

// TestStreamLineInit: a worker's init line leaves out what claude did not
// report (no "model ," when the gateway omits the model).
func TestStreamLineInit(t *testing.T) {
	for _, c := range []struct {
		ev   flow.StreamEvent
		want string
	}{
		{flow.StreamEvent{Type: "system", Subtype: "init", Model: "haiku", SessionID: "s-1"}, "  started (model haiku, session s-1)"},
		{flow.StreamEvent{Type: "system", Subtype: "init", SessionID: "s-1"}, "  started (session s-1)"},
		{flow.StreamEvent{Type: "system", Subtype: "init", Model: "haiku"}, "  started (model haiku)"},
		{flow.StreamEvent{Type: "system", Subtype: "init"}, "  started"},
	} {
		if got := streamLine(c.ev); got != c.want {
			t.Errorf("streamLine(%+v) = %q, want %q", c.ev, got, c.want)
		}
	}
}
