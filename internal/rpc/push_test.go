package rpc

import (
	"strings"
	"testing"
)

// TestPushLineEncodedOncePerSeq: a snapshot is encoded once per Seq and the
// bytes are shared by every subscriber; Seq 0 is always encoded afresh.
func TestPushLineEncodedOncePerSeq(t *testing.T) {
	s := &server{}
	a, err := s.pushLine(&Snapshot{Seq: 4, Shown: "x"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.pushLine(&Snapshot{Seq: 4, Shown: "x"})
	if &a[0] != &b[0] {
		t.Error("the same Seq was encoded twice")
	}
	if !strings.HasSuffix(string(a), "}\n") || !strings.Contains(string(a), `"shown":"x"`) {
		t.Errorf("push line = %q", a)
	}
	if c, _ := s.pushLine(&Snapshot{Seq: 5, Shown: "y"}); !strings.Contains(string(c), `"shown":"y"`) {
		t.Errorf("Seq 5 line = %q", c)
	}
	z1, _ := s.pushLine(&Snapshot{Shown: "p"})
	z2, _ := s.pushLine(&Snapshot{Shown: "q"})
	if !strings.Contains(string(z1), `"shown":"p"`) || !strings.Contains(string(z2), `"shown":"q"`) {
		t.Errorf("Seq 0 lines = %q, %q", z1, z2)
	}
}
