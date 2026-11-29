package tmux

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestResourceUnbindsDroppedKeys: re-sourcing the conf on a running server
// replaces the key table. A key moved or unbound in [keys] stops working
// (source-file alone only adds bindings), its Hangul duplicate too, and a
// non-default key bound by the previous conf (OptKeys) is unbound as well.
func TestResourceUnbindsDroppedKeys(t *testing.T) {
	bin, _ := fakeBin(t, "bin")
	c := newTestClient(t)
	render := func(keys map[string]string) string {
		t.Helper()
		bs, errs := Bindings(keys, bin)
		if len(errs) > 0 {
			t.Fatalf("bindings %v: %v", keys, errs)
		}
		var prev []string
		if c.HasServer(context.Background()) {
			prev = strings.Fields(mustRun(t, c, "show-options", "-gqv", OptKeys))
		}
		conf, err := RenderConf(ConfData{AdhocBin: bin, SidebarWidth: 34, Colors: testColors, Bindings: bs, PrevKeys: prev})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "tmux.conf")
		if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	rootKeys := func() map[string]bool {
		out := map[string]bool{}
		for _, l := range strings.Split(mustRun(t, c, "list-keys", "-T", "root"), "\n") {
			if f := strings.Fields(l); len(f) >= 4 {
				out[f[3]] = true
			}
		}
		return out
	}

	c.ConfigFile = render(map[string]string{"next": "F5"})
	startServer(t, c)
	if got := rootKeys(); !got["F5"] || got["M-j"] || !got["M-w"] || !got["M-ㅈ"] {
		t.Fatalf("first conf: root keys %v", got)
	}
	if got := " " + mustRun(t, c, "show-options", "-gqv", OptKeys) + " "; !strings.Contains(got, " F5 ") || !strings.Contains(got, " M-ㅈ ") {
		t.Errorf("%s = %q", OptKeys, got)
	}

	mustRun(t, c, "source-file", render(map[string]string{"next": "M-l", "grid": "none"}))
	got := rootKeys()
	for _, k := range []string{"F5", "M-w", "M-ㅈ", "M-j", "M-ㅓ"} {
		if got[k] {
			t.Errorf("%s still bound after the re-source", k)
		}
	}
	for _, k := range []string{"M-l", "M-ㅣ", "M-k", "M-x", "M-/"} {
		if !got[k] {
			t.Errorf("%s not bound after the re-source", k)
		}
	}

	mustRun(t, c, "source-file", render(nil))
	got = rootKeys()
	if got["M-l"] || got["M-ㅣ"] || !got["M-j"] || !got["M-w"] {
		t.Errorf("back to the defaults: root keys %v", got)
	}
}
