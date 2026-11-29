package usage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// now is the fixed clock of every test: a day after the fixtures were
// recorded, well inside Retention.
var now = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func fixture(t testing.TB, rel string) string {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "fixtures", rel)
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	return p
}

func readFile(t testing.TB, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t testing.TB, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendFile(t testing.TB, p string, b []byte) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func update(t testing.TB, c *Cache, p string) Stats {
	t.Helper()
	st, err := c.Update(p, now)
	if err != nil {
		t.Fatalf("Update(%s): %v", p, err)
	}
	return st
}

// parse is a one-shot full scan, the reference incremental results are
// compared with.
func parse(t testing.TB, p string) *Cache {
	t.Helper()
	c := &Cache{}
	update(t, c, p)
	return c
}

func jsonStr(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// assistant renders one assistant transcript line the way claude writes it.
func assistant(id, model, ts string, in, out, cr, cw int64) string {
	return fmt.Sprintf(`{"parentUuid":"p","isSidechain":false,"message":{"model":%s,"id":%s,"type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d}},"type":"assistant","uuid":%s,"timestamp":%s}`+"\n",
		jsonStr(model), jsonStr(id), in, cw, cr, out, jsonStr("u-"+id), jsonStr(ts))
}

func TestUsageParsesFixture(t *testing.T) {
	t.Run("transcript", func(t *testing.T) {
		p := filepath.Join("testdata", "transcript-usage.jsonl")
		c := &Cache{}
		st := update(t, c, p)

		want := Tokens{Input: 14, Output: 162, CacheRead: 1003, CacheWrite: 5204}
		if c.Totals.Tokens != want {
			t.Errorf("totals = %+v, want %+v", c.Totals.Tokens, want)
		}
		if c.Totals.Messages != 3 {
			t.Errorf("messages = %d, want 3 (msg_A once, msg_B, req_C; synthetic ignored)", c.Totals.Messages)
		}
		wantModels := map[string]Tokens{
			"claude-opus-5-5":  {Input: 11, Output: 122, CacheRead: 1003, CacheWrite: 204},
			"claude-haiku-5-5": {Input: 3, Output: 40, CacheRead: 0, CacheWrite: 5000},
		}
		if len(c.Totals.Models) != len(wantModels) {
			t.Errorf("models = %v, want %v", c.Totals.Models, wantModels)
		}
		for m, w := range wantModels {
			if got := c.Totals.Models[m]; got != w {
				t.Errorf("model %s = %+v, want %+v", m, got, w)
			}
		}
		if f := time.Date(2026, 11, 28, 14, 35, 15, 977e6, time.UTC); !c.Totals.First.Equal(f) {
			t.Errorf("first = %v, want %v", c.Totals.First, f)
		}
		if l := time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC); !c.Totals.Last.Equal(l) {
			t.Errorf("last = %v, want %v", c.Totals.Last, l)
		}
		if st.Lines != 11 || st.Records != 4 || st.Skipped != 0 || st.Rescanned {
			t.Errorf("stats = %+v, want 11 lines, 4 records (msg_A twice), 0 skipped", st)
		}
		if size := int64(len(readFile(t, p))); c.Offset != size || st.Read != size {
			t.Errorf("offset %d read %d, want %d", c.Offset, st.Read, size)
		}

		// Hourly buckets: 14:00 (msg_A), 15:00 (msg_B), 01:00 next day (req_C).
		if len(c.Hours) != 3 {
			t.Fatalf("hours = %+v, want 3 buckets", c.Hours)
		}
		since := c.Since(time.Date(2026, 11, 28, 15, 30, 0, 0, time.UTC)) // hour granularity
		if w := (Tokens{Input: 4, Output: 42, CacheRead: 3, CacheWrite: 5004}); since != w {
			t.Errorf("since 15:30 = %+v, want %+v", since, w)
		}
		if got := c.Since(time.Time{}); got != want {
			t.Errorf("since zero = %+v, want totals %+v", got, want)
		}
		kst := time.FixedZone("KST", 9*3600)
		// 2026-11-29 10:00 KST: local midnight is 2026-11-28 15:00 UTC.
		today := Today(time.Date(2026, 11, 29, 10, 0, 0, 0, kst), c)
		if w := (Tokens{Input: 4, Output: 42, CacheRead: 3, CacheWrite: 5004}); today != w {
			t.Errorf("today (KST) = %+v, want %+v", today, w)
		}
	})

	headless := []struct {
		file     string
		want     Tokens
		messages int64
	}{
		// Repeated message ids (one line per content block) count once;
		// result/task_progress usage lines are not assistant messages.
		{"headless/p-gw-workflow.jsonl", Tokens{Input: 8, Output: 32, CacheRead: 80726, CacheWrite: 15889}, 4},
		// Subagent messages (parent_tool_use_id set) are counted too.
		{"headless/p-stream-subagent-background-forwarded.jsonl", Tokens{Input: 10, Output: 15, CacheRead: 81305, CacheWrite: 44149}, 4},
		// The same message id 7 lines apart (stream events in between).
		{"headless/p-stream-json-hooks-partial.jsonl", Tokens{Input: 2, Output: 5, CacheRead: 34405}, 1},
		// Only a <synthetic> zero-usage message.
		{"headless/p-stream-bare-init-tools.jsonl", Tokens{}, 0},
	}
	for _, h := range headless {
		t.Run(h.file, func(t *testing.T) {
			c := parse(t, fixture(t, h.file))
			if c.Totals.Tokens != h.want || c.Totals.Messages != h.messages {
				t.Errorf("totals = %+v (%d msgs), want %+v (%d msgs)", c.Totals.Tokens, c.Totals.Messages, h.want, h.messages)
			}
			if h.messages > 0 && c.Totals.Models["claude-haiku-5-5"] != h.want {
				t.Errorf("models = %v", c.Totals.Models)
			}
		})
	}

	t.Run("redacted real transcript", func(t *testing.T) {
		// The redacted transcript has its usage stripped: the parser must
		// walk the real schema without errors and report nothing.
		p := fixture(t, "identity/transcript-full-session-redacted.jsonl")
		c := &Cache{}
		st := update(t, c, p)
		if !c.Totals.Tokens.IsZero() || st.Skipped != 0 || st.Lines != 111 {
			t.Errorf("totals %+v stats %+v, want zero totals over 111 lines", c.Totals, st)
		}
		if c.Offset != int64(len(readFile(t, p))) {
			t.Errorf("offset %d, want whole file", c.Offset)
		}
	})
}

func TestUsageIncremental(t *testing.T) {
	src := readFile(t, filepath.Join("testdata", "transcript-usage.jsonl"))
	ref := parse(t, filepath.Join("testdata", "transcript-usage.jsonl"))

	t.Run("appends byte by byte chunks match a full scan", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		writeFile(t, p, nil)
		c := &Cache{}
		var read int64
		// Odd chunk sizes split lines (and JSON tokens) anywhere.
		for i := 0; i < len(src); i += 97 {
			appendFile(t, p, src[i:min(i+97, len(src))])
			// Persist and reload between polls, as the daemon does.
			s, err := c.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			c = LoadCache(s)
			st := update(t, c, p)
			if st.Rescanned {
				t.Fatalf("chunk at %d: unexpected rescan", i)
			}
			read += st.Read
			if c.Offset > 0 && src[c.Offset-1] != '\n' {
				t.Fatalf("offset %d not at a line boundary", c.Offset)
			}
		}
		if c.Totals.Tokens != ref.Totals.Tokens || c.Totals.Messages != ref.Totals.Messages {
			t.Errorf("incremental %+v, full %+v", c.Totals, ref.Totals)
		}
		if len(c.Hours) != len(ref.Hours) {
			t.Errorf("hours %+v, want %+v", c.Hours, ref.Hours)
		}
		// Each poll re-reads at most the pending partial line.
		if bound := int64(len(src)) * 4; read > bound {
			t.Errorf("read %d bytes over the polls, want well under %d", read, bound)
		}
	})

	t.Run("partial line waits for its newline", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		line := assistant("msg_P", "claude-opus-5-5", "2026-11-29T10:00:00Z", 1, 2, 3, 4)
		writeFile(t, p, []byte(line[:len(line)/2]))
		c := &Cache{}
		update(t, c, p)
		if c.Offset != 0 || !c.Totals.IsZero() {
			t.Fatalf("partial line consumed: offset %d totals %+v", c.Offset, c.Totals)
		}
		appendFile(t, p, []byte(line[len(line)/2:]))
		update(t, c, p)
		if w := (Tokens{1, 2, 3, 4}); c.Totals.Tokens != w || c.Offset != int64(len(line)) {
			t.Errorf("totals %+v offset %d, want %+v at %d", c.Totals.Tokens, c.Offset, w, len(line))
		}
	})

	t.Run("cost is O(new bytes) on a large transcript", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "big.jsonl")
		size := genTranscript(t, p, 8<<20)
		c := &Cache{}
		if st := update(t, c, p); st.Read != size {
			t.Fatalf("first scan read %d, want %d", st.Read, size)
		}
		before := c.Totals
		line := assistant("msg_new", "claude-opus-5-5", "2026-11-29T11:00:00Z", 5, 6, 7, 8)
		appendFile(t, p, []byte(line))
		st := update(t, c, p)
		if st.Rescanned || st.Read != int64(len(line)) || st.Records != 1 {
			t.Fatalf("append: %+v, want exactly %d bytes read, 1 record", st, len(line))
		}
		if got := c.Totals.Input - before.Input; got != 5 {
			t.Errorf("input grew by %d, want 5", got)
		}
		if st := update(t, c, p); st.Read != 0 {
			t.Errorf("unchanged file read %d bytes", st.Read)
		}
	})

	t.Run("truncation rescans", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		writeFile(t, p, src)
		c := parse(t, p)
		short := []byte(assistant("msg_T", "claude-opus-5-5", "2026-11-29T10:00:00Z", 1, 1, 1, 1))
		writeFile(t, p, short) // smaller than Offset
		st := update(t, c, p)
		if !st.Rescanned || c.Totals.Tokens != (Tokens{1, 1, 1, 1}) || c.Totals.Messages != 1 {
			t.Errorf("after truncation: %+v %+v", st, c.Totals)
		}
	})

	t.Run("replacement by a larger file rescans", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		writeFile(t, p, src)
		c := parse(t, p)
		var other bytes.Buffer
		for other.Len() <= len(src) {
			other.WriteString(assistant(fmt.Sprintf("msg_R%d", other.Len()), "claude-haiku-5-5", "2026-11-29T10:00:00Z", 1, 0, 0, 0))
		}
		writeFile(t, p, other.Bytes()) // rotated: new content, larger
		st := update(t, c, p)
		ref := parse(t, p)
		if !st.Rescanned || c.Totals.Tokens != ref.Totals.Tokens {
			t.Errorf("after rotation: %+v got %+v want %+v", st, c.Totals.Tokens, ref.Totals.Tokens)
		}
		if _, ok := c.Totals.Models["claude-opus-5-5"]; ok {
			t.Errorf("old models survived the rescan: %v", c.Totals.Models)
		}
	})

	t.Run("rewrite past the offset with the same head rescans", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		writeFile(t, p, src)
		c := parse(t, p)
		// Same first lines, different tail, longer than before.
		cut := bytes.Index(src, []byte(`"uuid":"u-2"`))
		cut = bytes.LastIndexByte(src[:cut], '\n') + 1
		var rewritten bytes.Buffer
		rewritten.Write(src[:cut])
		for rewritten.Len() <= len(src)+100 {
			rewritten.WriteString(assistant(fmt.Sprintf("msg_W%d", rewritten.Len()), "claude-opus-5-5", "2026-11-29T10:00:00Z", 2, 0, 0, 0))
		}
		writeFile(t, p, rewritten.Bytes())
		st := update(t, c, p)
		ref := parse(t, p)
		if !st.Rescanned || c.Totals.Tokens != ref.Totals.Tokens {
			t.Errorf("after rewrite: %+v got %+v want %+v", st, c.Totals.Tokens, ref.Totals.Tokens)
		}
	})

	t.Run("another path rescans", func(t *testing.T) {
		dir := t.TempDir()
		a, b := filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "b.jsonl")
		writeFile(t, a, src)
		writeFile(t, b, []byte(assistant("msg_B1", "m", "2026-11-29T10:00:00Z", 9, 0, 0, 0)))
		c := parse(t, a)
		if st := update(t, c, b); !st.Rescanned || c.Totals.Input != 9 || c.Path != b {
			t.Errorf("path switch: %+v %+v", st, c.Totals)
		}
	})

	t.Run("stored cache round trip and invalid values", func(t *testing.T) {
		s, err := ref.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		back := LoadCache(s)
		if back.Totals.Tokens != ref.Totals.Tokens || back.Offset != ref.Offset || len(back.Hours) != len(ref.Hours) {
			t.Errorf("round trip lost data: %+v", back)
		}
		for _, bad := range []string{"", "{", `{"version":999,"offset":5}`, "null"} {
			if c := LoadCache(bad); c.Offset != 0 || c.Version != 0 {
				t.Errorf("LoadCache(%q) = %+v, want fresh", bad, c)
			}
		}
	})

	t.Run("retention prunes old hours", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		writeFile(t, p, []byte(
			assistant("old", "m", "2026-11-01T10:00:00Z", 100, 0, 0, 0)+
				assistant("new", "m", "2026-11-29T10:00:00Z", 1, 0, 0, 0)))
		c := parse(t, p)
		if c.Totals.Input != 101 {
			t.Errorf("totals keep everything: %d", c.Totals.Input)
		}
		if len(c.Hours) != 1 || c.Since(time.Time{}).Input != 1 {
			t.Errorf("hours = %+v, want only the recent bucket", c.Hours)
		}
	})
}

func TestUsageTolerantToCorruption(t *testing.T) {
	a := assistant("msg_1", "claude-opus-5-5", "2026-11-29T10:00:00Z", 1, 10, 100, 1000)
	b := assistant("msg_2", "claude-opus-5-5", "2026-11-29T10:05:00Z", 2, 20, 200, 2000)
	ab := Tokens{3, 30, 300, 3000}
	// A record cut off mid-write (after its usage, before its closing
	// braces), as a crash leaves it.
	torn := b[:len(b)-60]
	if !strings.Contains(torn, `"usage"`) {
		t.Fatalf("torn record %q lost its usage key", torn)
	}

	cases := []struct {
		name    string
		data    string
		want    Tokens
		skipped int
	}{
		{"NUL padding between records", a + strings.Repeat("\x00", 4096) + b, ab, 0},
		{"torn line then NULs then a record", a + torn + "\x00\x00\x00" + b, ab, 1},
		{"NULs trailing a record on its line", strings.TrimSuffix(a, "\n") + "\x00\x00\n" + b, ab, 0},
		{"torn line without NULs", torn + "\n" + a + b, ab, 1},
		{"garbage and binary", "garbage\n\xff\xfe\x01\x02\n" + a + `{"usage" assistant}` + "\n" + b, ab, 1},
		{"CRLF line endings", strings.ReplaceAll(a+b, "\n", "\r\n"), ab, 0},
		{"blank lines", "\n\n  \n" + a + "\n\n" + b, ab, 0},
		{"message is not an object", `{"type":"assistant","message":"usage"}` + "\n" + a + b, ab, 0},
		{"usage of the wrong type", `{"type":"assistant","message":{"id":"x","usage":"lots"}}` + "\n" + a + b, ab, 1},
		{"negative counts clamp to zero",
			strings.Replace(a, `"input_tokens":1`, `"input_tokens":-50`, 1) + b,
			Tokens{2, 30, 300, 3000}, 0},
		{"repeated id keeps the per-field maximum", a +
			strings.Replace(a, `"output_tokens":10`, `"output_tokens":15`, 1) + a + b,
			Tokens{3, 35, 300, 3000}, 0},
		{"huge numbers do not crash", `{"type":"assistant","message":{"id":"h","usage":{"input_tokens":1e999}}}` + "\n" + a + b, ab, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "t.jsonl")
			writeFile(t, p, []byte(tc.data))
			c := &Cache{}
			st := update(t, c, p)
			if c.Totals.Tokens != tc.want {
				t.Errorf("totals = %+v, want %+v", c.Totals.Tokens, tc.want)
			}
			if st.Skipped != tc.skipped {
				t.Errorf("skipped = %d, want %d", st.Skipped, tc.skipped)
			}
			if c.Offset != int64(len(tc.data)) {
				t.Errorf("offset = %d, want %d", c.Offset, len(tc.data))
			}
		})
	}

	t.Run("oversized line is skipped across polls", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		writeFile(t, p, []byte(a))
		// An enormous line still being written: no newline yet.
		huge := bytes.Repeat([]byte("x"), MaxLine+1)
		appendFile(t, p, []byte(`{"type":"user","content":"`))
		appendFile(t, p, huge)
		c := &Cache{}
		update(t, c, p)
		if !c.Skip || c.Offset != int64(len(a)+len(`{"type":"user","content":"`)+len(huge)) {
			t.Fatalf("skip=%v offset=%d: oversized partial line should be committed and skipped", c.Skip, c.Offset)
		}
		// The next poll reads only the new bytes.
		appendFile(t, p, []byte(`"}`+"\n"+b))
		st := update(t, c, p)
		if c.Skip || st.Read != int64(len(`"}`+"\n"+b)) || st.Skipped != 1 {
			t.Errorf("after the line ended: skip=%v stats=%+v", c.Skip, st)
		}
		if c.Totals.Tokens != ab {
			t.Errorf("totals = %+v, want %+v", c.Totals.Tokens, ab)
		}
	})

	t.Run("hostile model names are sanitized", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		name := "evil\x1b]52;c;AAAA\x07model" + strings.Repeat("z", 100)
		writeFile(t, p, []byte(assistant("msg_e", name, "2026-11-29T10:00:00Z", 1, 1, 1, 1)))
		c := parse(t, p)
		if len(c.Totals.Models) != 1 {
			t.Fatalf("models = %v", c.Totals.Models)
		}
		for m := range c.Totals.Models {
			if len(m) > maxModelLen || strings.ContainsAny(m, "\x1b\x07") {
				t.Errorf("model %q not sanitized", m)
			}
		}
	})

	t.Run("missing timestamp uses now", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		writeFile(t, p, []byte(`{"type":"assistant","message":{"id":"n","model":"m","usage":{"input_tokens":4}}}`+"\n"))
		c := parse(t, p)
		if got := c.Since(now); got.Input != 4 || !c.Totals.Last.Equal(now) {
			t.Errorf("since now = %+v last = %v", got, c.Totals.Last)
		}
	})

	t.Run("missing file and non-regular paths", func(t *testing.T) {
		c := &Cache{}
		_, err := c.Update(filepath.Join(t.TempDir(), "nope.jsonl"), now)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("missing file: err = %v", err)
		}
		if _, err := c.Update(t.TempDir(), now); err == nil {
			t.Errorf("directory: want an error")
		}
	})
}

func TestSumHelpers(t *testing.T) {
	dir := t.TempDir()
	p1, p2 := filepath.Join(dir, "1.jsonl"), filepath.Join(dir, "2.jsonl")
	writeFile(t, p1, []byte(
		assistant("a", "opus", "2026-11-28T09:00:00Z", 10, 0, 0, 0)+
			assistant("b", "opus", "2026-11-29T09:00:00Z", 1, 0, 0, 0)))
	writeFile(t, p2, []byte(assistant("c", "haiku", "2026-11-29T11:59:00Z", 0, 5, 0, 0)))
	c1, c2 := parse(t, p1), parse(t, p2)

	sum := Sum(c1, nil, c2)
	if sum.Tokens != (Tokens{Input: 11, Output: 5}) || sum.Messages != 3 || len(sum.Models) != 2 {
		t.Errorf("Sum = %+v", sum)
	}
	if !sum.First.Equal(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)) ||
		!sum.Last.Equal(time.Date(2026, 11, 29, 11, 59, 0, 0, time.UTC)) {
		t.Errorf("Sum first/last = %v %v", sum.First, sum.Last)
	}
	if got := Today(now, c1, c2, nil); got != (Tokens{Input: 1, Output: 5}) {
		t.Errorf("Today = %+v", got)
	}
	if got := SumSince(now.Add(-48*time.Hour), c1, c2); got.Total() != 16 {
		t.Errorf("SumSince 48h = %+v", got)
	}
	kst := time.FixedZone("KST", 9*3600)
	if got := StartOfDay(time.Date(2026, 11, 29, 0, 30, 0, 0, kst)); !got.Equal(time.Date(2026, 11, 28, 15, 0, 0, 0, time.UTC)) {
		t.Errorf("StartOfDay = %v", got)
	}
}

func TestFormat(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{
		{0, "0"}, {7, "7"}, {999, "999"},
		{1000, "1.0k"}, {1234, "1.2k"}, {9949, "9.9k"}, {9950, "10k"},
		{12345, "12k"}, {123456, "123k"}, {999499, "999k"}, {999500, "1.0M"},
		{1_234_567, "1.2M"}, {45_600_000, "46M"}, {999_999_999, "1.0G"},
		{3_400_000_000, "3.4G"}, {-1500, "-1.5k"},
		{9_223_372_036_854_775_807, "9.2E"}, {-9_223_372_036_854_775_808, "-9.2E"},
	} {
		if got := Format(tc.n); got != tc.want {
			t.Errorf("Format(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
	if s := (Tokens{1200, 340, 12_000_000, 1_100_000}).String(); s != "in 1.2k out 340 cache r 12M w 1.1M" {
		t.Errorf("Tokens.String = %q", s)
	}
}

// genTranscript writes a synthetic transcript of about size bytes shaped
// like a real one: user turns with tool results, multi-block assistant
// responses, metadata. It returns the exact size.
func genTranscript(t testing.TB, p string, size int) int64 {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	result := strings.Repeat("lorem ipsum dolor sit amet ", 60)
	var buf bytes.Buffer
	var n int64
	for i := 0; n < int64(size); i++ {
		buf.Reset()
		ts := now.Add(-time.Duration(i) * time.Second).Format(time.RFC3339Nano)
		fmt.Fprintf(&buf, `{"parentUuid":"p%d","isSidechain":false,"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_%d","type":"tool_result","content":%q}]},"uuid":"u%d","timestamp":%q}`+"\n", i, i, result, i, ts)
		line := assistant(fmt.Sprintf("msg_%d", i), "claude-opus-5-5", ts, 3, 50, 20000, 400)
		buf.WriteString(line)
		buf.WriteString(line) // second content block of the same response
		if i%50 == 0 {
			fmt.Fprintf(&buf, `{"type":"custom-title","customTitle":"bench","sessionId":"s"}`+"\n")
		}
		m, err := f.Write(buf.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		n += int64(m)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return n
}

// BenchmarkUsageFullScan50MB is the cost of a first scan (or a rescan
// after rotation) of a 50 MB transcript.
func BenchmarkUsageFullScan50MB(b *testing.B) {
	p := filepath.Join(b.TempDir(), "big.jsonl")
	size := genTranscript(b, p, 50<<20)
	b.SetBytes(size)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		c := &Cache{}
		if _, err := c.Update(p, now); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkUsageIncremental50MB is the cost of one poll after a response
// was appended to a 50 MB transcript: it reads only the new bytes, so it
// stays in microseconds however large the file is.
func BenchmarkUsageIncremental50MB(b *testing.B) {
	p := filepath.Join(b.TempDir(), "big.jsonl")
	genTranscript(b, p, 50<<20)
	c := &Cache{}
	if _, err := c.Update(p, now); err != nil {
		b.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	var read int64
	i := 0
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		i++
		line := assistant(fmt.Sprintf("msg_inc_%d", i), "claude-opus-5-5", "2026-11-29T11:00:00Z", 1, 2, 3, 4)
		if _, err := f.WriteString(line); err != nil {
			b.Fatal(err)
		}
		st, err := c.Update(p, now)
		if err != nil {
			b.Fatal(err)
		}
		read += st.Read
	}
	b.ReportMetric(float64(read)/float64(i), "bytes-read/op")
}
