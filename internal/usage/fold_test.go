package usage

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestUpdateFIFODoesNotBlock: a FIFO named *.jsonl with no writer is
// refused at once instead of hanging the open.
func TestUpdateFIFODoesNotBlock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.jsonl")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := (&Cache{}).Update(p, now)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Update of a FIFO succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Update of a FIFO blocked")
	}
}

// TestFutureTimestampsCountNow: a response stamped in the future counts
// in the current hour (not a bucket that sits in "today" for good and is
// never pruned).
func TestFutureTimestampsCountNow(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.jsonl")
	var b []byte
	for i := range 50 {
		ts := now.Add(time.Duration(48+i) * time.Hour).Format(time.RFC3339)
		b = append(b, assistant("f"+string(rune('a'+i%26))+string(rune('a'+i/26)), "m", ts, 1, 0, 0, 0)...)
	}
	b = append(b, assistant("near", "m", now.Add(30*time.Minute).Format(time.RFC3339), 1, 0, 0, 0)...)
	writeFile(t, p, b)
	c := parse(t, p)
	if c.Totals.Input != 51 {
		t.Fatalf("input = %d, want 51", c.Totals.Input)
	}
	if len(c.Hours) != 1 {
		t.Fatalf("%d hourly buckets, want 1 (future stamps count now): %+v", len(c.Hours), c.Hours)
	}
	if got := Today(now, c).Input; got != 51 {
		t.Fatalf("today = %d, want 51", got)
	}
}

// TestFold: folding moves totals and buckets into an archive, keeps the
// read position (no re-read, no double count), and counts later growth
// once.
func TestFold(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.jsonl")
	writeFile(t, p, []byte(assistant("a", "m", now.Add(-2*time.Hour).Format(time.RFC3339), 10, 1, 0, 0)+
		assistant("b", "m", now.Add(-10*24*time.Hour).Format(time.RFC3339), 5, 0, 0, 0)))
	c := parse(t, p)
	arch := &Cache{Version: CacheVersion}
	arch.Fold(c, now)
	if !c.Folded() || c.Offset == 0 {
		t.Fatalf("folded cache = %+v", c)
	}
	if arch.Totals.Input != 15 || arch.Totals.Messages != 2 {
		t.Fatalf("archive totals = %+v", arch.Totals)
	}
	if len(arch.Hours) != 1 || SumSince(now.Add(-24*time.Hour), arch).Input != 10 {
		t.Fatalf("archive buckets = %+v (the 10-day-old one is past Retention)", arch.Hours)
	}
	if st := update(t, c, p); st.Read != 0 || st.Rescanned {
		t.Fatalf("Update after Fold = %+v, want nothing read", st)
	}
	appendFile(t, p, []byte(assistant("c", "m", now.Format(time.RFC3339), 7, 0, 0, 0)))
	update(t, c, p)
	if got := Sum(c, arch).Input; got != 22 {
		t.Fatalf("total after growth = %d, want 22", got)
	}
	if c.Folded() {
		t.Fatal("cache with new usage reads as folded")
	}
}
