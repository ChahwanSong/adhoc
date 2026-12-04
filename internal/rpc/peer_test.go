package rpc

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/guardwin"
)

// peerHandler answers "peer" with the PeerFrom of the call.
type peerHandler struct{ testHandler }

func (h *peerHandler) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == "peer" {
		p, ok := PeerFrom(ctx)
		if !ok {
			return nil, nil
		}
		return p, nil
	}
	return h.testHandler.Handle(ctx, method, params)
}

func TestPeerCredSelf(t *testing.T) {
	h := &peerHandler{testHandler: *newTestHandler()}
	path, stop := startServer(t, h)
	defer stop()
	c, err := Dial(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var p Peer
	if err := c.Call(context.Background(), "peer", nil, &p); err != nil {
		t.Fatal(err)
	}
	if p.PID != os.Getpid() || p.UID != os.Getuid() {
		t.Fatalf("peer = %+v, want pid %d uid %d", p, os.Getpid(), os.Getuid())
	}
	if _, ok := PeerFrom(context.Background()); ok {
		t.Error("no peer in a plain context")
	}
	if p, ok := PeerFrom(WithPeer(context.Background(), Peer{PID: 7})); !ok || p.PID != 7 {
		t.Error("WithPeer")
	}
}

func TestWindowTypesJSON(t *testing.T) {
	in := GuardWindowCheckParams{SID: "s", ClaudePID: 3, ModeKnown: true, PermissionMode: "default",
		Refs: []guardwin.Ref{{Kind: guardwin.KindDanger, Pattern: "reboot", Host: "gpu3", Known: true, Dynamic: true,
			Critical: true, Indirect: true, Fallback: true}}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out GuardWindowCheckParams
	if err := json.Unmarshal(b, &out); err != nil || !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip: %s\n%+v", b, out)
	}
	b, _ = json.Marshal(SessionView{ID: "x"})
	if strings.Contains(string(b), "window") {
		t.Errorf("Window not omitted: %s", b)
	}
	w := WindowView{Until: time.Unix(100, 0)}
	if w.Left(time.Unix(40, 0)) != 60*time.Second || w.Left(time.Unix(200, 0)) != 0 {
		t.Error("Left")
	}
}
