// Package usage totals the token usage recorded in Claude Code transcripts.
//
// A transcript is a JSONL file that claude appends to. Every API response
// shows up as one or more "assistant" lines (one per content block) that
// carry message.usage; the lines of one response share message.id, so a
// response is counted once. Cache is the per-transcript state the daemon
// persists (as JSON in the store's kv table under KVPrefix+session id):
// Update reads only the bytes appended since the previous call, so the cost
// of a poll is O(new bytes) however large the transcript has grown.
//
// The parser never trusts the file. NUL bytes (left behind by a crash or a
// preallocated page) count as record separators, since valid JSONL never
// contains a raw NUL; a line without its trailing newline is left for the
// next Update; malformed or oversized lines are skipped; and a transcript
// that was truncated, rotated or replaced is rescanned from the start.
package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// KVPrefix prefixes the kv key a session's Cache is stored under.
	KVPrefix = "usage/"

	// CacheVersion is bumped whenever Cache's meaning changes; a stored
	// cache of another version is discarded and the transcript rescanned.
	CacheVersion = 1

	// MaxLine is the longest line the parser buffers. Longer lines (huge
	// tool results, pasted images) are skipped without being held in
	// memory; assistant lines carrying usage are far smaller.
	MaxLine = 16 << 20

	// Retention is how long hourly buckets are kept for Since.
	Retention = 8 * 24 * time.Hour

	// headLen bounds the prefix fingerprint that detects a replaced file;
	// tailLen bounds the fingerprint of the bytes just before Offset that
	// detects a file truncated and rewritten past the old offset.
	headLen = 256
	tailLen = 64

	// recentIDs bounds the message ids remembered for de-duplication. The
	// lines of one response are written back to back, so a short window
	// is enough.
	recentIDs = 32

	// maxClockSkew is how far in the future a response timestamp may be
	// before it is treated as "now".
	maxClockSkew = time.Hour

	maxModelLen = 64
	readBufSize = 64 << 10

	// foldRecent is how many de-duplication ids Fold keeps in a folded
	// cache (enough for a response whose lines straddle the fold).
	foldRecent = 4
)

// Tokens is a token count split the way the API bills it.
type Tokens struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

// Add adds o to t.
func (t *Tokens) Add(o Tokens) {
	t.Input += o.Input
	t.Output += o.Output
	t.CacheRead += o.CacheRead
	t.CacheWrite += o.CacheWrite
}

// Total is the sum of all four counts.
func (t Tokens) Total() int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

// IsZero reports whether every count is zero.
func (t Tokens) IsZero() bool { return t == Tokens{} }

// String renders t compactly, e.g. "in 1.2k out 340 cache r 12M w 1.1M".
func (t Tokens) String() string {
	return "in " + Format(t.Input) + " out " + Format(t.Output) +
		" cache r " + Format(t.CacheRead) + " w " + Format(t.CacheWrite)
}

// Totals is the usage of one transcript, or of several added together.
type Totals struct {
	Tokens
	// Models splits Tokens by message.model when the transcript names it.
	Models map[string]Tokens `json:"models,omitempty"`
	// Messages counts distinct API responses.
	Messages int64 `json:"messages"`
	// First and Last are the timestamps of the first and last response.
	First time.Time `json:"first,omitzero"`
	Last  time.Time `json:"last,omitzero"`
}

// Merge adds o to t.
func (t *Totals) Merge(o Totals) {
	t.Tokens.Add(o.Tokens)
	for m, v := range o.Models {
		if t.Models == nil {
			t.Models = make(map[string]Tokens, len(o.Models))
		}
		cur := t.Models[m]
		cur.Add(v)
		t.Models[m] = cur
	}
	t.Messages += o.Messages
	if !o.First.IsZero() && (t.First.IsZero() || o.First.Before(t.First)) {
		t.First = o.First
	}
	if o.Last.After(t.Last) {
		t.Last = o.Last
	}
}

// Bucket holds the tokens of responses whose timestamp falls in the UTC
// hour starting at Hour (unix seconds).
type Bucket struct {
	Hour int64 `json:"hour"`
	Tokens
}

// Seen remembers how much of a response has already been counted, so its
// other lines add only what grew (the last line may carry the final
// output_tokens of a streamed response).
type Seen struct {
	ID string `json:"id"`
	Tokens
}

// Stats describes one Update call.
type Stats struct {
	Read      int64 // bytes read past the previous offset
	Lines     int   // complete lines consumed
	Records   int   // lines that added usage
	Skipped   int   // malformed or oversized lines
	Rescanned bool  // the transcript was read again from the start
}

// Cache is the incremental parse state of one transcript. The zero value
// is ready to use. It is not safe for concurrent use.
type Cache struct {
	Version int    `json:"version"`
	Path    string `json:"path"`
	// Offset is the number of bytes consumed; it always sits just after a
	// newline (or inside a line being skipped, see Skip).
	Offset int64 `json:"offset"`
	// Size is the file size seen by the last Update.
	Size int64 `json:"size"`
	// HeadLen/HeadSum fingerprint the first bytes of the file.
	HeadLen int    `json:"head_len,omitempty"`
	HeadSum uint64 `json:"head_sum,omitempty"`
	// TailSum fingerprints the min(64, Offset) bytes before Offset.
	TailSum uint64 `json:"tail_sum,omitempty"`
	// Skip is set while the rest of an oversized line is being discarded.
	Skip bool `json:"skip,omitempty"`

	Totals Totals   `json:"totals"`
	Hours  []Bucket `json:"hours,omitempty"`
	Recent []Seen   `json:"recent,omitempty"`
}

// LoadCache decodes a cache stored with Marshal. An empty, corrupt or
// outdated value yields a fresh cache (and the transcript is rescanned);
// it is never an error, since the transcript is the source of truth.
func LoadCache(s string) *Cache {
	c := &Cache{}
	if s == "" || json.Unmarshal([]byte(s), c) != nil || c.Version != CacheVersion {
		return &Cache{}
	}
	return c
}

// Marshal encodes c for the store.
func (c *Cache) Marshal() (string, error) {
	b, err := json.Marshal(c)
	return string(b), err
}

// Update folds the lines appended to the transcript at path since the
// previous call into c. A cache for another path, of another version, or
// whose file was truncated or replaced is reset and the file rescanned.
// now stamps responses without a timestamp and ages out old buckets.
// On error c is left consistent (possibly partly advanced) and the next
// Update resumes from where this one stopped.
func (c *Cache) Update(path string, now time.Time) (Stats, error) {
	var st Stats
	// Non-blocking: a FIFO named *.jsonl (no writer) must not hang the
	// open; the regular-file check below then refuses it.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return st, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return st, err
	}
	if !fi.Mode().IsRegular() {
		return st, fmt.Errorf("usage: %s is not a regular file", path)
	}
	size := fi.Size()

	if !c.matches(f, path, size) {
		st.Rescanned = c.Path != "" // not the first scan
		c.reset(path)
	}
	defer c.prune(now)
	if size > c.Offset {
		if _, err := f.Seek(c.Offset, io.SeekStart); err != nil {
			return st, err
		}
		n := size - c.Offset
		err = c.consume(io.LimitReader(f, n), int(min(n, readBufSize)), now, &st)
		if serr := c.stamp(f, size); err == nil {
			err = serr
		}
	}
	c.Size = size
	return st, err
}

// matches reports whether c describes (a prefix of) the file f at path.
func (c *Cache) matches(f *os.File, path string, size int64) bool {
	if c.Version != CacheVersion || c.Path != path || c.Offset > size || c.Offset < 0 {
		return false
	}
	if c.HeadLen > 0 {
		if int64(c.HeadLen) > size {
			return false
		}
		if sum, err := checksum(f, 0, c.HeadLen); err != nil || sum != c.HeadSum {
			return false
		}
	}
	if n := min(int64(tailLen), c.Offset); n > 0 {
		if sum, err := checksum(f, c.Offset-n, int(n)); err != nil || sum != c.TailSum {
			return false
		}
	}
	return true
}

// stamp refreshes the head and tail fingerprints after a read.
func (c *Cache) stamp(f *os.File, size int64) error {
	if c.HeadLen < headLen && size > int64(c.HeadLen) {
		n := int(min(int64(headLen), size))
		sum, err := checksum(f, 0, n)
		if err != nil {
			return err
		}
		c.HeadLen, c.HeadSum = n, sum
	}
	c.TailSum = 0
	if n := min(int64(tailLen), c.Offset); n > 0 {
		sum, err := checksum(f, c.Offset-n, int(n))
		if err != nil {
			return err
		}
		c.TailSum = sum
	}
	return nil
}

func checksum(f *os.File, off int64, n int) (uint64, error) {
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, off); err != nil {
		return 0, err
	}
	h := fnv.New64a()
	h.Write(buf)
	return h.Sum64(), nil
}

func (c *Cache) reset(path string) {
	*c = Cache{Version: CacheVersion, Path: path}
}

// consume reads r line by line, committing Offset only past complete
// lines (or past bytes of a line being skipped). bufSize sizes the read
// buffer, so a small append does not allocate a full 64 KiB.
func (c *Cache) consume(r io.Reader, bufSize int, now time.Time, st *Stats) error {
	br := bufio.NewReaderSize(r, bufSize)
	var long []byte // a line longer than the reader's buffer, so far
	for {
		chunk, rerr := br.ReadSlice('\n')
		st.Read += int64(len(chunk))
		complete := rerr == nil
		switch {
		case c.Skip:
			c.Offset += int64(len(chunk))
			if complete {
				c.Skip = false
				st.Lines++
				st.Skipped++
			}
		case complete && len(long) == 0:
			c.Offset += int64(len(chunk))
			st.Lines++
			c.line(chunk, now, st)
		case complete:
			long = append(long, chunk...)
			c.Offset += int64(len(long))
			st.Lines++
			c.line(long, now, st)
			long = nil
		case len(long)+len(chunk) > MaxLine:
			// Give up on this line without holding it: commit what was
			// read and discard the rest up to the next newline.
			c.Offset += int64(len(long) + len(chunk))
			long = nil
			c.Skip = true
		default:
			long = append(long, chunk...)
		}
		switch {
		case rerr == nil, rerr == bufio.ErrBufferFull:
		case rerr == io.EOF:
			return nil // a partial line in long is re-read next time
		default:
			return rerr
		}
	}
}

var (
	needleUsage     = []byte(`"usage"`)
	needleAssistant = []byte(`assistant`)
)

// line handles one complete line. NUL runs split it into records.
func (c *Cache) line(b []byte, now time.Time, st *Stats) {
	if bytes.IndexByte(b, 0) < 0 {
		c.record(b, now, st)
		return
	}
	for _, seg := range bytes.Split(b, []byte{0}) {
		c.record(seg, now, st)
	}
}

// transcriptLine is the part of a transcript line the parser reads;
// message is decoded only for assistant lines.
type transcriptLine struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	RequestID string          `json:"requestId"`
	Message   json.RawMessage `json:"message"`
}

type apiMessage struct {
	ID    string `json:"id"`
	Model string `json:"model"`
	Usage *struct {
		Input      int64 `json:"input_tokens"`
		Output     int64 `json:"output_tokens"`
		CacheRead  int64 `json:"cache_read_input_tokens"`
		CacheWrite int64 `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

func (c *Cache) record(b []byte, now time.Time, st *Stats) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return
	}
	// Cheap filter first: most lines (user turns, tool results, metadata)
	// carry no usage and are never decoded.
	if !bytes.Contains(b, needleUsage) || !bytes.Contains(b, needleAssistant) {
		return
	}
	var ln transcriptLine
	if err := json.Unmarshal(b, &ln); err != nil {
		st.Skipped++
		return
	}
	if ln.Type != "assistant" || len(ln.Message) == 0 || ln.Message[0] != '{' {
		return
	}
	var msg apiMessage
	if err := json.Unmarshal(ln.Message, &msg); err != nil {
		st.Skipped++
		return
	}
	if msg.Usage == nil {
		return
	}
	u := msg.Usage
	tok := Tokens{
		Input:      max(u.Input, 0),
		Output:     max(u.Output, 0),
		CacheRead:  max(u.CacheRead, 0),
		CacheWrite: max(u.CacheWrite, 0),
	}
	model := cleanModel(msg.Model)
	if model == "<synthetic>" { // client-side placeholder, never billed
		return
	}
	id := msg.ID
	if id == "" {
		id = ln.RequestID
	}
	newMsg := true
	if id != "" {
		var counted Tokens
		counted, newMsg = c.seen(id, tok)
		tok = Tokens{
			Input:      max(tok.Input-counted.Input, 0),
			Output:     max(tok.Output-counted.Output, 0),
			CacheRead:  max(tok.CacheRead-counted.CacheRead, 0),
			CacheWrite: max(tok.CacheWrite-counted.CacheWrite, 0),
		}
	}
	if tok.IsZero() && !newMsg {
		return
	}
	ts, err := time.Parse(time.RFC3339Nano, ln.Timestamp)
	if err != nil || ts.After(now.Add(maxClockSkew)) {
		// No timestamp, or one in the future (a skewed clock, a corrupt
		// line): count it now, so it neither sits in "today" for good
		// nor escapes pruning.
		ts = now
	}
	ts = ts.UTC()

	t := &c.Totals
	t.Tokens.Add(tok)
	if model != "" {
		if t.Models == nil {
			t.Models = make(map[string]Tokens)
		}
		m := t.Models[model]
		m.Add(tok)
		t.Models[model] = m
	}
	if newMsg {
		t.Messages++
	}
	if t.First.IsZero() || ts.Before(t.First) {
		t.First = ts
	}
	if ts.After(t.Last) {
		t.Last = ts
	}
	c.addHour(ts, tok)
	st.Records++
}

// seen returns what was already counted for id (and whether id is new),
// and remembers the per-field maximum of that and tok.
func (c *Cache) seen(id string, tok Tokens) (counted Tokens, isNew bool) {
	for i := len(c.Recent) - 1; i >= 0; i-- {
		s := &c.Recent[i]
		if s.ID != id {
			continue
		}
		counted = s.Tokens
		s.Input = max(s.Input, tok.Input)
		s.Output = max(s.Output, tok.Output)
		s.CacheRead = max(s.CacheRead, tok.CacheRead)
		s.CacheWrite = max(s.CacheWrite, tok.CacheWrite)
		return counted, false
	}
	if len(c.Recent) >= recentIDs {
		c.Recent = append(c.Recent[:0], c.Recent[len(c.Recent)-recentIDs+1:]...)
	}
	c.Recent = append(c.Recent, Seen{ID: id, Tokens: tok})
	return Tokens{}, true
}

func (c *Cache) addHour(ts time.Time, tok Tokens) {
	if tok.IsZero() {
		return
	}
	h := ts.Truncate(time.Hour).Unix()
	i := sort.Search(len(c.Hours), func(i int) bool { return c.Hours[i].Hour >= h })
	if i < len(c.Hours) && c.Hours[i].Hour == h {
		c.Hours[i].Add(tok)
		return
	}
	c.Hours = append(c.Hours, Bucket{})
	copy(c.Hours[i+1:], c.Hours[i:])
	c.Hours[i] = Bucket{Hour: h, Tokens: tok}
}

// prune drops buckets older than Retention before now.
func (c *Cache) prune(now time.Time) {
	cut := now.Add(-Retention).Truncate(time.Hour).Unix()
	i := sort.Search(len(c.Hours), func(i int) bool { return c.Hours[i].Hour >= cut })
	if i > 0 {
		c.Hours = append(c.Hours[:0], c.Hours[i:]...)
	}
}

// Prune drops buckets older than Retention before now.
func (c *Cache) Prune(now time.Time) { c.prune(now) }

// Fold moves o's totals and hourly buckets into c, an archive that sums
// caches no longer tracked one by one (c's own path and offset are not
// used). o keeps its read position and fingerprints, so its file is never
// counted twice nor read again from the start: if it grows later, only
// the new lines are counted, into o's (now empty) totals. Buckets older
// than Retention before now are dropped.
func (c *Cache) Fold(o *Cache, now time.Time) {
	if o == nil {
		return
	}
	c.Totals.Merge(o.Totals)
	for _, b := range o.Hours {
		c.addHour(time.Unix(b.Hour, 0).UTC(), b.Tokens)
	}
	c.prune(now)
	o.Totals, o.Hours = Totals{}, nil
	if len(o.Recent) > foldRecent {
		o.Recent = append([]Seen(nil), o.Recent[len(o.Recent)-foldRecent:]...)
	}
}

// Folded reports whether c holds no usage of its own (a fresh cache, or
// one whose usage Fold moved into an archive).
func (c *Cache) Folded() bool {
	return c.Totals.Messages == 0 && c.Totals.Tokens.IsZero() && len(c.Hours) == 0
}

// Since returns the tokens of responses at or after t, at hour
// granularity: the whole UTC hour containing t is included. Buckets older
// than Retention are gone, so an earlier t only reaches back that far.
func (c *Cache) Since(t time.Time) Tokens {
	var sum Tokens
	if c == nil {
		return sum
	}
	h := t.UTC().Truncate(time.Hour).Unix()
	i := sort.Search(len(c.Hours), func(i int) bool { return c.Hours[i].Hour >= h })
	for _, b := range c.Hours[i:] {
		sum.Add(b.Tokens)
	}
	return sum
}

// Sum adds up the totals of caches (nil entries are ignored).
func Sum(caches ...*Cache) Totals {
	var t Totals
	for _, c := range caches {
		if c != nil {
			t.Merge(c.Totals)
		}
	}
	return t
}

// SumSince adds up Since(t) over caches.
func SumSince(t time.Time, caches ...*Cache) Tokens {
	var sum Tokens
	for _, c := range caches {
		sum.Add(c.Since(t))
	}
	return sum
}

// StartOfDay is local midnight of the day containing now.
func StartOfDay(now time.Time) time.Time {
	y, m, d := now.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, now.Location())
}

// Today adds up the tokens recorded since local midnight.
func Today(now time.Time, caches ...*Cache) Tokens {
	return SumSince(StartOfDay(now), caches...)
}

// Format renders a token count for narrow columns: "999", "1.2k", "12k",
// "123k", "1.2M", "12M", "1.2G". Values are rounded to nearest.
func Format(n int64) string {
	if n < 0 {
		if n == -n { // math.MinInt64
			return "-9.2E"
		}
		return "-" + Format(-n)
	}
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	v := float64(n)
	for _, u := range []string{"k", "M", "G", "T", "P", "E"} {
		v /= 1000
		if v < 9.95 {
			return strconv.FormatFloat(v, 'f', 1, 64) + u
		}
		if v < 999.5 {
			return strconv.FormatFloat(v, 'f', 0, 64) + u
		}
	}
	return strconv.FormatFloat(v, 'f', 0, 64) + "E"
}

// cleanModel keeps model names safe to draw: printable ASCII only,
// bounded length. Anything else becomes '?'.
func cleanModel(s string) string {
	if len(s) > maxModelLen {
		s = s[:maxModelLen]
	}
	ok := true
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			ok = false
			break
		}
	}
	if ok {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			b.WriteByte('?')
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
