package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/usage"
)

// usageDaemon is a Daemon with just a store and the usage state.
func usageDaemon(t *testing.T) *Daemon {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "adhoc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Daemon{st: st, usage: newUsageState(), log: log.New(io.Discard, "", 0)}
}

func usageLine(id string, in int64, ts time.Time) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":%q,"model":"m","usage":{"input_tokens":%d,"output_tokens":0}}}`+"\n",
		ts.UTC().Format(time.RFC3339), id, in)
}

// TestUsageManySubagentTranscripts: a session with more transcripts than
// maxUsagePaths keeps every token in its total, and passes after the
// first read only the bytes appended (no file is read from the start
// again, the KV row is not rewritten when nothing moved).
func TestUsageManySubagentTranscripts(t *testing.T) {
	d := usageDaemon(t)
	ctx := t.Context()
	dir := t.TempDir()
	main := filepath.Join(dir, "conv.jsonl")
	now := time.Now()
	if err := os.WriteFile(main, []byte(usageLine("main", 10, now)), 0o600); err != nil {
		t.Fatal(err)
	}
	subs := filepath.Join(dir, "conv", "subagents")
	if err := os.MkdirAll(subs, 0o755); err != nil {
		t.Fatal(err)
	}
	const n = 80
	for i := range n {
		p := filepath.Join(subs, fmt.Sprintf("agent-%03d.jsonl", i))
		// Distinct timestamps so "least recently grown" is well defined.
		ts := now.Add(-time.Duration(n-i) * time.Minute)
		if err := os.WriteFile(p, []byte(usageLine(fmt.Sprintf("s%d", i), 10, ts)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := int64(10 * (n + 1))
	target := usageTarget{id: "s1", transcript: main}
	total := func() int64 {
		v := d.usage.sessionView("s1")
		if v == nil {
			return 0
		}
		return v.Input
	}
	d.updateUsage(ctx, []usageTarget{target})
	if got := total(); got != want {
		t.Fatalf("first pass total = %d, want %d", got, want)
	}
	kv := func() string {
		v, err := d.st.GetKV(ctx, usage.KVPrefix+"s1")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	row := kv()
	var su sessionUsage
	if err := json.Unmarshal([]byte(row), &su); err != nil {
		t.Fatal(err)
	}
	live := 0
	for _, c := range su.Caches {
		if !c.Folded() {
			live++
		}
	}
	if live > maxUsagePaths || su.Archive == nil || len(su.Caches) != n+1 {
		t.Fatalf("stored: %d entries, %d live, archive %v", len(su.Caches), live, su.Archive != nil)
	}
	for pass := range 3 {
		if moved := d.updateSessionUsage(ctx, target, time.Now()); moved {
			t.Fatalf("pass %d: nothing appended but the caches moved", pass)
		}
		d.refreshUsageViews(time.Now())
		if got := total(); got != want {
			t.Fatalf("pass %d total = %d, want %d", pass, got, want)
		}
	}
	if kv() != row {
		t.Fatal("KV row rewritten although nothing was appended")
	}
	// A folded file that grows is counted once more, from its offset.
	old := filepath.Join(subs, "agent-000.jsonl")
	f, err := os.OpenFile(old, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(usageLine("late", 5, time.Now())); err != nil {
		t.Fatal(err)
	}
	f.Close()
	d.updateUsage(ctx, []usageTarget{target})
	if got := total(); got != want+5 {
		t.Fatalf("total after a folded file grew = %d, want %d", got, want+5)
	}
	// A daemon restart reads the stored row (archive included).
	d2 := &Daemon{st: d.st, usage: newUsageState(), log: d.log}
	d2.updateUsage(ctx, []usageTarget{target})
	if v := d2.usage.sessionView("s1"); v == nil || v.Input != want+5 {
		t.Fatalf("after restart total = %+v, want %d", v, want+5)
	}
}

// TestUsageKilledSessionStaysInToday: killing a session keeps its tokens
// in today's total and in usage.get's window.
func TestUsageKilledSessionStaysInToday(t *testing.T) {
	d := usageDaemon(t)
	ctx := t.Context()
	dir := t.TempDir()
	now := time.Now()
	a := filepath.Join(dir, "a.jsonl")
	b := filepath.Join(dir, "b.jsonl")
	if err := os.WriteFile(a, []byte(usageLine("a", 100, now)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte(usageLine("b", 40, now)), 0o600); err != nil {
		t.Fatal(err)
	}
	d.updateUsage(ctx, []usageTarget{{id: "a", transcript: a}, {id: "b", transcript: b}})
	if got := d.usage.todayOf([]string{"a", "b"}); got == nil || got.Input != 140 {
		t.Fatalf("today before kill = %+v", got)
	}
	d.updateUsage(ctx, []usageTarget{{id: "b", forget: true}})
	if got := d.usage.todayOf([]string{"a"}); got == nil || got.Input != 140 {
		t.Fatalf("today after killing b = %+v, want 140", got)
	}
	if _, err := d.st.GetKV(ctx, usage.KVPrefix+"b"); err == nil {
		t.Fatal("killed session's cache row kept")
	}
	// A new daemon (restart) still counts it.
	d2 := &Daemon{st: d.st, usage: newUsageState(), log: d.log}
	d2.updateUsage(ctx, []usageTarget{{id: "a", transcript: a}})
	if got := d2.usage.todayOf([]string{"a"}); got == nil || got.Input != 140 {
		t.Fatalf("today after restart = %+v, want 140", got)
	}
	res := d2.usageGetFor(ctx, rpc.UsageParams{Since: now.Add(-time.Hour)}, []usageTarget{{id: "a", transcript: a}})
	if res.Killed.Input != 40 || res.SinceTotal.Input != 140 || res.Today.Input != 140 || res.Total.Input != 100 ||
		len(res.Sessions) != 1 || res.Sessions[0].ID != "a" {
		t.Fatalf("usage.get = %+v", res)
	}
}

// TestUsageGetAfterKillDoesNotRecount: a usage.get whose target list was
// taken before a kill, but that reads after the kill was processed, does
// not read the killed session's transcript again from the start (its
// tokens would count twice) nor recreate its deleted KV row.
func TestUsageGetAfterKillDoesNotRecount(t *testing.T) {
	d := usageDaemon(t)
	ctx := t.Context()
	now := time.Now()
	x := filepath.Join(t.TempDir(), "x.jsonl")
	if err := os.WriteFile(x, []byte(usageLine("x", 100, now)), 0o600); err != nil {
		t.Fatal(err)
	}
	target := usageTarget{id: "x", transcript: x}
	d.updateUsage(ctx, []usageTarget{target})
	d.updateUsage(ctx, []usageTarget{{id: "x", forget: true}})
	res := d.usageGetFor(ctx, rpc.UsageParams{Since: now.Add(-time.Hour)}, []usageTarget{target})
	if res.SinceTotal.Input != 100 || res.Today.Input != 100 || res.Killed.Input != 100 || len(res.Sessions) != 0 {
		t.Fatalf("usage.get after kill = %+v, want 100 counted once (as killed)", res)
	}
	if _, err := d.st.GetKV(ctx, usage.KVPrefix+"x"); err == nil {
		t.Fatal("killed session's cache row recreated")
	}
	if got := d.usage.todayOf(nil); got == nil || got.Input != 100 {
		t.Fatalf("today after kill = %+v, want 100", got)
	}
	// A second forget (duplicate request) does not archive it twice.
	d.updateUsage(ctx, []usageTarget{{id: "x", forget: true}})
	if got := d.usage.todayOf(nil); got == nil || got.Input != 100 {
		t.Fatalf("today after a repeated forget = %+v, want 100", got)
	}
}
