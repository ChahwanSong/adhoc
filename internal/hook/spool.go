package hook

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// AppendSpool appends ev as one JSON line to the spool file at path,
// creating it with mode 0600. The write uses O_APPEND under an exclusive
// flock so concurrent hooks never interleave. A line longer than
// MaxSpoolLine is shrunk (Raw dropped first, then LastMessage cut) instead
// of being written oversized.
//
// If cutting LastMessage is not enough, Error, Message and PromptHead are
// cut too; a line that still does not fit is an error.
//
// The spool's directory is created when missing, but not its parent: a
// removed state directory tree (an uninstall, a deleted test home) is never
// recreated by a late hook. While the file holds MaxSpoolSize bytes or
// more, the event is dropped with ErrSpoolFull.
func AppendSpool(path string, ev Event) error {
	line, err := spoolLine(ev)
	if err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("hook: spool: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("hook: spool: %w", err)
	}
	defer f.Close()
	if err := flock(f, syscall.LOCK_EX); err != nil {
		return err
	}
	if fi, err := f.Stat(); err == nil && fi.Size() >= MaxSpoolSize {
		return ErrSpoolFull
	}
	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("hook: spool: %w", err)
	}
	return nil
}

// ErrSpoolFull is returned by AppendSpool when the spool file has reached
// MaxSpoolSize.
var ErrSpoolFull = errors.New("hook: spool is full")

// spoolLine encodes ev as a newline-terminated line of at most MaxSpoolLine
// bytes.
func spoolLine(ev Event) ([]byte, error) {
	fits := func() ([]byte, bool, error) {
		b, err := json.Marshal(ev)
		if err != nil {
			return nil, false, fmt.Errorf("hook: spool: %w", err)
		}
		b = append(b, '\n')
		return b, len(b) <= MaxSpoolLine, nil
	}
	b, ok, err := fits()
	if ok || err != nil {
		return b, err
	}
	ev.Raw = nil
	// Each cut removes at least the excess (escaping only makes the JSON
	// form longer than the string), so one pass per field suffices.
	for _, field := range []*string{&ev.LastMessage, &ev.Error, &ev.Message, &ev.PromptHead} {
		if b, ok, err = fits(); ok || err != nil {
			return b, err
		}
		*field = truncate(*field, max(0, len(*field)-(len(b)-MaxSpoolLine)))
	}
	if b, ok, err = fits(); ok || err != nil {
		return b, err
	}
	return nil, fmt.Errorf("hook: spool: %s event does not fit in %d bytes", ev.Event, MaxSpoolLine)
}

// ReadSpool returns every event in the spool file at path in file order;
// callers sort by TS before replaying. A missing file yields no events and
// no error; malformed lines are skipped.
func ReadSpool(path string) ([]Event, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("hook: spool: %w", err)
	}
	defer f.Close()
	if err := flock(f, syscall.LOCK_SH); err != nil {
		return nil, err
	}
	return readEvents(f)
}

// TruncateSpool empties the spool file at path, under the same flock as
// AppendSpool, once the daemon has replayed it. A missing file is not an
// error.
//
// Events appended between ReadSpool and TruncateSpool are lost; DrainSpool
// does both under one lock.
func TruncateSpool(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("hook: spool: %w", err)
	}
	defer f.Close()
	if err := flock(f, syscall.LOCK_EX); err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return fmt.Errorf("hook: spool: %w", err)
	}
	return nil
}

// DrainSpool returns the spool's events in file order (like ReadSpool) and
// empties the file under a single exclusive flock, so an event a hook
// appends concurrently is either returned or left for the next drain, never
// lost. A missing file yields no events and no error.
//
// Only the raw bytes are read under the lock (the file is capped near
// MaxSpoolSize); decoding happens after the lock is released, so hooks
// spooling meanwhile wait for a file read, not for JSON decoding.
func DrainSpool(path string) ([]Event, error) {
	data, err := takeSpool(path)
	if err != nil || len(data) == 0 {
		return nil, err
	}
	return readEvents(bytes.NewReader(data))
}

// takeSpool returns the spool file's contents and truncates it under one
// exclusive flock.
func takeSpool(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("hook: spool: %w", err)
	}
	defer f.Close()
	if err := flock(f, syscall.LOCK_EX); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("hook: spool: %w", err)
	}
	if err := f.Truncate(0); err != nil {
		return nil, fmt.Errorf("hook: spool: %w", err)
	}
	return data, nil
}

// readEvents decodes one Event per line, skipping blank and malformed
// lines (including a torn last line).
func readEvents(r io.Reader) ([]Event, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var evs []Event
	for {
		line, err := br.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			var ev Event
			if json.Unmarshal(line, &ev) == nil && ev.Event != "" {
				evs = append(evs, ev)
			}
		}
		if errors.Is(err, io.EOF) {
			return evs, nil
		}
		if err != nil {
			return evs, fmt.Errorf("hook: spool: %w", err)
		}
	}
}

// flock takes how (LOCK_EX or LOCK_SH) on f, retrying on EINTR. The lock is
// released when f is closed.
func flock(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("hook: spool: flock %s: %w", f.Name(), err)
		}
	}
}
