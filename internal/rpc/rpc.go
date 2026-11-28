// Package rpc is the line-delimited JSON protocol between the daemon and its
// clients (sidebar, CLI, popups, tmux hooks) over a unix socket (spec §5.3).
//
// Every line is one JSON object. Clients send Request; the server answers
// with Response carrying the same ID. After a successful state.subscribe
// call the server also writes Push lines on that connection. A line with a
// non-empty "event" field is a Push; anything else is a Response.
package rpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Method names.
const (
	MethodPing             = "daemon.ping"       // result: PingResult
	MethodStateGet         = "state.get"         // result: Snapshot
	MethodStateSubscribe   = "state.subscribe"   // result: null, then Push lines
	MethodSessionNew       = "session.new"       // params: NewParams; result: NewResult
	MethodSessionShow      = "session.show"      // params: IDParams
	MethodSessionNext      = "session.next"      // no params
	MethodSessionPrev      = "session.prev"      // no params
	MethodSessionJump      = "session.jump"      // params: JumpParams
	MethodSessionAttention = "session.attention" // show next needs_input / unread done session; no-op if none
	MethodSessionKill      = "session.kill"      // params: IDParams
	MethodSessionResume    = "session.resume"    // params: IDParams; empty ID = shown session
	MethodSessionRename    = "session.rename"    // params: RenameParams
	MethodUIFocus          = "ui.focus"          // params: FocusParams
	MethodTmuxEvent        = "tmux.event"        // params: TmuxEventParams
	MethodDaemonShutdown   = "daemon.shutdown"   // no params
	// MethodHookIngest carries one Claude Code hook event from `adhoc hook`.
	// params: a hook.Event as JSON (rpc does not import package hook, which
	// depends on rpc); result: null. Unmapped events are dropped silently.
	MethodHookIngest    = "hook.ingest"
	MethodSessionEvents = "session.events" // params: EventsParams; result: EventsResult
	// MethodDaemonRestoreStatus reports the restore reconciler's progress
	// (v0.3); result: RestoreStatus.
	MethodDaemonRestoreStatus = "daemon.restoreStatus"
)

// Push.Event values.
const EventSnapshot = "snapshot"

// Focus values (Snapshot.Focus and FocusParams.Target).
const (
	FocusSidebar = "sidebar"
	FocusSlot    = "slot"
	FocusToggle  = "toggle" // FocusParams.Target only
)

// Request is a client call.
type Request struct {
	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response answers the Request with the same ID. Error is non-empty on
// failure, in which case Result is absent.
type Response struct {
	ID     int64           `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Push is an unsolicited server message on a subscribed connection.
type Push struct {
	Event    string    `json:"event"` // EventSnapshot
	Snapshot *Snapshot `json:"snapshot,omitempty"`
}

// Snapshot is the complete UI-relevant daemon state.
type Snapshot struct {
	Version  string         `json:"version"`  // daemon version
	Shown    string         `json:"shown"`    // id of the session in the slot, "" = placeholder
	Focus    string         `json:"focus"`    // FocusSidebar | FocusSlot
	Sessions []SessionView  `json:"sessions"` // stable order: pinned, then sort order; archived excluded
	Counts   map[string]int `json:"counts"`   // status.State string -> count
	Seq      uint64         `json:"seq"`      // increases with every published change
	// Restore is the restore reconciler's progress while it launches
	// sessions after a restart (v0.3); nil when no restore is running.
	Restore *RestoreStatus `json:"restore,omitempty"`
}

// RestoreStatus is the progress of the restore reconciler: Done of Total
// planned launches have been handled. Running is false once all are.
type RestoreStatus struct {
	Running bool `json:"running"`
	Done    int  `json:"done"`
	Total   int  `json:"total"`
}

// SessionView is one sidebar row.
type SessionView struct {
	ID      string    `json:"id"`
	Short   string    `json:"short"` // first 8 characters of ID (window name is "s-"+Short)
	Name    string    `json:"name"`
	Cwd     string    `json:"cwd"`
	State   string    `json:"state"` // a status.State string
	Detail  string    `json:"detail"`
	Profile string    `json:"profile"`
	Unread  bool      `json:"unread"`
	Pinned  bool      `json:"pinned"`
	Dead    bool      `json:"dead"`  // pane is dead (remain-on-exit) or missing
	Index   int       `json:"index"` // 1-based position in Sessions (M-1..M-9 target)
	Since   time.Time `json:"since"` // when State last changed

	// v0.2 fields. They are omitted when empty, so v0.1 peers decode
	// snapshots unchanged and their zero values mean "unknown / none".
	Tool        string `json:"tool,omitempty"`        // tool of the current/last tool call (status.Info.Tool)
	Subagents   int    `json:"subagents,omitempty"`   // running subagents (len(status.Info.Subagents))
	LastMessage string `json:"lastMessage,omitempty"` // last assistant message (status.Info.LastMessage)
	Attention   bool   `json:"attention,omitempty"`   // needs the user (status.Info.Attention)
}

// EventsParams are the session.events parameters (ID resolved as
// IDParams). Limit <= 0 means the daemon default (50).
type EventsParams struct {
	ID    string `json:"id"`
	Limit int    `json:"limit,omitempty"`
}

// EventsResult is the session.events result: the newest Limit events of
// the session, oldest first.
type EventsResult struct {
	Events []EventView `json:"events"`
}

// EventView is one recorded session event (a hook event or a daemon-side
// observation such as a state change).
type EventView struct {
	TS     time.Time `json:"ts"`
	Kind   string    `json:"kind"`   // e.g. hook event name "PermissionRequest"
	Detail string    `json:"detail"` // short human-readable detail, may be ""
}

// PingResult is the daemon.ping result.
type PingResult struct {
	Version string `json:"version"`
	PID     int    `json:"pid"`
}

// NewParams are the session.new parameters. Empty Profile = default
// profile; Trust = the user agreed to trust Cwd (spec §6.3).
type NewParams struct {
	Name    string `json:"name"`
	Cwd     string `json:"cwd"`
	Profile string `json:"profile,omitempty"`
	Trust   bool   `json:"trust,omitempty"`
}

// NewResult is the session.new result.
type NewResult struct {
	ID string `json:"id"`
}

// IDParams select one session. The daemon resolves ID as an exact session
// id, then an exact name, then an unambiguous id prefix of at least 4
// characters (e.g. Short), so CLI arguments can be passed through unchanged.
// Names win over prefixes so a short name such as "b" or "cafe" is never
// taken for an id prefix.
type IDParams struct {
	ID string `json:"id"`
}

// JumpParams are the session.jump parameters; Index is 1-based.
type JumpParams struct {
	Index int `json:"index"`
}

// RenameParams are the session.rename parameters (ID resolved as IDParams).
type RenameParams struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// FocusParams are the ui.focus parameters.
type FocusParams struct {
	Target string `json:"target"` // FocusSidebar | FocusSlot | FocusToggle
}

// TmuxEventParams carry a tmux hook (`adhoc hook-tmux died <pane> <status>
// <signal>` -> Kind "died").
type TmuxEventParams struct {
	Kind   string `json:"kind"`
	Pane   string `json:"pane"`
	Status int    `json:"status"`
	Signal int    `json:"signal"`
}

// Handler is implemented by the daemon.
type Handler interface {
	// Handle executes one method. The result is JSON-encoded into
	// Response.Result; an error becomes Response.Error.
	Handle(ctx context.Context, method string, params json.RawMessage) (any, error)
	// Subscribe returns a channel that delivers the current snapshot
	// immediately and then every change (intermediate snapshots may be
	// skipped for slow readers; the latest is never lost), plus a cancel
	// func that releases the subscription.
	Subscribe() (<-chan Snapshot, func())
}

const (
	maxLineSize = 16 << 20 // largest accepted line (a snapshot with many sessions)
	// writeTimeout bounds one line write. A peer that stops reading for this
	// long is disconnected instead of tying up a goroutine forever.
	writeTimeout      = 10 * time.Second
	shutdownGrace     = 2 * time.Second // in-flight requests may finish after ctx is done
	staleProbeTimeout = 500 * time.Millisecond
)

var errClosed = fmt.Errorf("rpc: connection closed: %w", net.ErrClosed)

// Serve listens on sockPath (removing a stale socket file first, mode 0600)
// and serves h until ctx is done. state.subscribe is handled by Serve itself
// using h.Subscribe; every other method goes to h.Handle.
//
// The parent directory is created with mode 0700 if missing. Serve refuses to
// start when sockPath is not a socket or another server answers on it.
// Requests on one connection run concurrently and receive ctx; a panic in
// Handle becomes an error response. When ctx is done Serve stops accepting,
// lets in-flight requests answer for a short grace period, closes every
// connection, removes the socket and returns nil.
func Serve(ctx context.Context, sockPath string, h Handler) error {
	ln, err := listen(sockPath)
	if err != nil {
		return err
	}
	defer ln.Close()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()

	s := &server{ctx: ctx, h: h, conns: map[*serverConn]struct{}{}}
	var wg sync.WaitGroup
	backoff := 5 * time.Millisecond
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			// Transient failures such as EMFILE: back off and retry.
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
			}
			backoff = min(backoff*2, time.Second)
			continue
		}
		backoff = 5 * time.Millisecond
		c := s.add(nc)
		wg.Go(c.serve)
	}
	s.shutdown(&wg)
	return nil
}

// MaxSocketPath is the longest unix socket path Linux accepts (sun_path is
// 108 bytes including the terminating NUL).
const MaxSocketPath = 107

// CheckSocketPath reports a socket path too long to bind or dial, which the
// kernel would otherwise reject with a bare "invalid argument".
func CheckSocketPath(sockPath string) error {
	if len(sockPath) > MaxSocketPath {
		return fmt.Errorf("rpc: socket path %s is %d bytes, longer than the %d-byte unix socket limit; use a shorter ADHOC_HOME or XDG_RUNTIME_DIR",
			sockPath, len(sockPath), MaxSocketPath)
	}
	return nil
}

func listen(sockPath string) (*net.UnixListener, error) {
	if err := CheckSocketPath(sockPath); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, fmt.Errorf("rpc: create socket dir: %w", err)
	}
	if err := removeStale(sockPath); err != nil {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("rpc: listen: %w", err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		ln.Close()
		return nil, fmt.Errorf("rpc: chmod socket: %w", err)
	}
	return ln, nil
}

// removeStale deletes a socket left behind by a dead server. Only a socket
// that actively refuses connections is removed.
func removeStale(sockPath string) error {
	fi, err := os.Lstat(sockPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("rpc: %w", err)
	}
	if fi.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("rpc: %s exists and is not a socket", sockPath)
	}
	nc, err := net.DialTimeout("unix", sockPath, staleProbeTimeout)
	if err == nil {
		nc.Close()
		return fmt.Errorf("rpc: %s: another server is listening", sockPath)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("rpc: probe existing socket: %w", err)
	}
	if err := os.Remove(sockPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("rpc: remove stale socket: %w", err)
	}
	return nil
}

type server struct {
	ctx   context.Context
	h     Handler
	mu    sync.Mutex
	conns map[*serverConn]struct{}
}

func (s *server) add(nc net.Conn) *serverConn {
	c := &serverConn{s: s, nc: nc, done: make(chan struct{})}
	s.mu.Lock()
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	return c
}

func (s *server) remove(c *serverConn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

func (s *server) shutdown(wg *sync.WaitGroup) {
	s.mu.Lock()
	conns := make([]*serverConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	// Wake every reader so no new requests are taken; in-flight requests
	// (e.g. daemon.shutdown itself) still get their response written.
	for _, c := range conns {
		c.nc.SetReadDeadline(time.Now())
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(shutdownGrace):
		// A handler is ignoring ctx; drop the connections and leave it.
		for _, c := range conns {
			c.nc.Close()
		}
	}
}

type serverConn struct {
	s        *server
	nc       net.Conn
	wmu      sync.Mutex
	inflight sync.WaitGroup
	done     chan struct{} // closed once the connection is torn down

	subMu      sync.Mutex
	subscribed bool
}

func (c *serverConn) serve() {
	defer c.s.remove(c)
	sc := bufio.NewScanner(c.nc)
	sc.Buffer(make([]byte, 0, 64<<10), maxLineSize)
	for sc.Scan() {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			c.write(Response{Error: "rpc: malformed request: " + err.Error()})
			continue
		}
		c.inflight.Go(func() { c.handle(req) })
	}
	c.inflight.Wait()
	close(c.done)
	c.nc.Close()
}

func (c *serverConn) handle(req Request) {
	resp := Response{ID: req.ID}
	switch req.Method {
	case "":
		resp.Error = "rpc: missing method"
	case MethodStateSubscribe:
		err := c.subscribe(req.ID)
		if err == nil {
			return // subscribe wrote the response before the first push
		}
		resp.Error = err.Error()
	default:
		res, err := c.call(req)
		if err != nil {
			resp.Error = err.Error()
			if resp.Error == "" {
				resp.Error = "rpc: " + req.Method + " failed"
			}
		} else {
			resp.Result = res
		}
	}
	c.write(resp)
}

func (c *serverConn) call(req Request) (raw json.RawMessage, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("rpc: %s panicked: %v", req.Method, r)
		}
	}()
	res, err := c.s.h.Handle(c.s.ctx, req.Method, req.Params)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, nil
	}
	raw, err = json.Marshal(res)
	if err != nil {
		return nil, fmt.Errorf("rpc: encode %s result: %w", req.Method, err)
	}
	return raw, nil
}

// subscribe registers with the handler and streams snapshots to the peer.
// The handler's channel is drained continuously into a single "latest" slot,
// so a slow peer never backs up the daemon: intermediate snapshots are
// dropped and the newest one is always written next.
func (c *serverConn) subscribe(id int64) error {
	c.subMu.Lock()
	if c.subscribed {
		c.subMu.Unlock()
		return errors.New("rpc: already subscribed")
	}
	c.subscribed = true
	c.subMu.Unlock()

	ch, cancel := c.s.h.Subscribe()
	var (
		mu     sync.Mutex
		latest Snapshot
		have   bool
		ended  bool
	)
	notify := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case snap, ok := <-ch:
				mu.Lock()
				if ok {
					latest, have = snap, true
				} else {
					ended = true
				}
				mu.Unlock()
				select {
				case notify <- struct{}{}:
				default:
				}
				if !ok {
					return
				}
			case <-c.done:
				return
			}
		}
	}()

	// The response goes out before any push so the client sees them in order.
	c.write(Response{ID: id})
	go func() {
		defer cancel()
		for {
			select {
			case <-notify:
			case <-c.done:
				return
			}
			mu.Lock()
			snap, ok, end := latest, have, ended
			have = false
			mu.Unlock()
			if ok {
				if err := c.write(Push{Event: EventSnapshot, Snapshot: &snap}); err != nil {
					return
				}
			}
			if end {
				// The handler ended the subscription; closing the
				// connection tells the client its stream is over.
				c.nc.Close()
				return
			}
		}
	}()
	return nil
}

// write sends one line. A failed or timed-out write leaves the stream in an
// unknown state, so the connection is closed.
func (c *serverConn) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.nc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := c.nc.Write(b); err != nil {
		c.nc.Close()
		return err
	}
	return nil
}

// Client is a connection to the daemon. Call and Subscribe may be used
// concurrently on the same Client.
type Client struct {
	conn   net.Conn
	path   string
	nextID atomic.Int64
	wmu    sync.Mutex

	mu         sync.Mutex
	pending    map[int64]chan Response
	subscribed bool
	latest     *Snapshot     // newest pushed snapshot not yet handed out
	notify     chan struct{} // cap 1; signalled when latest is set
	readErr    error         // why the read loop ended (valid after done)

	done      chan struct{} // closed when the read loop ends
	closeOnce sync.Once
	closeErr  error
}

// Dial connects to sockPath, failing after timeout.
func Dial(sockPath string, timeout time.Duration) (*Client, error) {
	if err := CheckSocketPath(sockPath); err != nil {
		return nil, err
	}
	nc, err := net.DialTimeout("unix", sockPath, timeout)
	if err != nil {
		return nil, fmt.Errorf("rpc: dial %s: %w", sockPath, err)
	}
	c := &Client{
		conn:    nc,
		path:    sockPath,
		pending: map[int64]chan Response{},
		notify:  make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

// Path returns the socket path the Client was dialed with (used to redial).
func (c *Client) Path() string {
	return c.path
}

// incoming is the union of Response and Push as seen on the wire.
type incoming struct {
	ID       int64           `json:"id"`
	Result   json.RawMessage `json:"result"`
	Error    string          `json:"error"`
	Event    string          `json:"event"`
	Snapshot *Snapshot       `json:"snapshot"`
}

func (c *Client) readLoop() {
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 0, 64<<10), maxLineSize)
	var err error
	for sc.Scan() {
		var m incoming
		if err = json.Unmarshal(sc.Bytes(), &m); err != nil {
			err = fmt.Errorf("malformed message: %w", err)
			break
		}
		if m.Event != "" {
			// Unknown events are ignored for forward compatibility.
			if m.Event == EventSnapshot && m.Snapshot != nil {
				c.mu.Lock()
				c.latest = m.Snapshot
				c.mu.Unlock()
				select {
				case c.notify <- struct{}{}:
				default:
				}
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- Response{ID: m.ID, Result: m.Result, Error: m.Error}
		}
	}
	if err == nil {
		err = sc.Err()
	}
	c.mu.Lock()
	c.readErr = err
	c.mu.Unlock()
	close(c.done)
	c.conn.Close()
}

func (c *Client) closedErr() error {
	c.mu.Lock()
	err := c.readErr
	c.mu.Unlock()
	if err == nil || errors.Is(err, net.ErrClosed) {
		return errClosed
	}
	return fmt.Errorf("rpc: connection closed: %v: %w", err, net.ErrClosed)
}

// Call sends method with params (nil = no params) and decodes the result
// into result (nil = discard). A Response.Error is returned as an error.
// Errors caused by a lost connection satisfy errors.Is(err, net.ErrClosed).
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	req := Request{ID: c.nextID.Add(1), Method: method}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("rpc: encode %s params: %w", method, err)
		}
		req.Params = raw
	}
	line, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("rpc: encode %s request: %w", method, err)
	}
	line = append(line, '\n')

	ch := make(chan Response, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return c.closedErr()
	default:
	}
	c.pending[req.ID] = ch
	c.mu.Unlock()

	if err := c.write(ctx, line); err != nil {
		c.forget(req.ID)
		return err
	}
	select {
	case resp := <-ch:
		return decodeResult(method, resp, result)
	case <-ctx.Done():
		c.forget(req.ID)
		return ctx.Err()
	case <-c.done:
		select {
		case resp := <-ch:
			return decodeResult(method, resp, result)
		default:
			return c.closedErr()
		}
	}
}

func decodeResult(method string, resp Response, result any) error {
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	if result == nil || len(resp.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(resp.Result, result); err != nil {
		return fmt.Errorf("rpc: decode %s result: %w", method, err)
	}
	return nil
}

func (c *Client) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// write sends one line. A partial write would corrupt the stream, so any
// write error closes the connection.
func (c *Client) write(ctx context.Context, line []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	deadline := time.Now().Add(writeTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	c.conn.SetWriteDeadline(deadline)
	if _, err := c.conn.Write(line); err != nil {
		c.conn.Close()
		select {
		case <-c.done:
			return c.closedErr()
		default:
			return fmt.Errorf("rpc: write: %w", err)
		}
	}
	return nil
}

// Subscribe issues state.subscribe and returns the snapshot stream. It may
// be called at most once per Client; the channel is closed when the
// connection drops, ctx is done or the Client is closed.
//
// A reader that falls behind skips intermediate snapshots but always
// receives the newest one, and never stalls Call on the same Client.
func (c *Client) Subscribe(ctx context.Context) (<-chan Snapshot, error) {
	c.mu.Lock()
	if c.subscribed {
		c.mu.Unlock()
		return nil, errors.New("rpc: already subscribed")
	}
	c.subscribed = true
	c.mu.Unlock()

	if err := c.Call(ctx, MethodStateSubscribe, nil, nil); err != nil {
		return nil, err
	}
	out := make(chan Snapshot)
	go func() {
		defer close(out)
		for {
			select {
			case <-c.notify:
			case <-ctx.Done():
				return
			case <-c.done:
				return
			}
			snap, ok := c.takeLatest()
			for ok {
				select {
				case out <- snap:
					ok = false
				case <-c.notify:
					// A newer snapshot replaced the one being held.
					if newer, have := c.takeLatest(); have {
						snap = newer
					}
				case <-ctx.Done():
					return
				case <-c.done:
					return
				}
			}
		}
	}()
	return out, nil
}

func (c *Client) takeLatest() (Snapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.latest == nil {
		return Snapshot{}, false
	}
	s := *c.latest
	c.latest = nil
	return s, true
}

// Close closes the connection.
func (c *Client) Close() error {
	c.closeOnce.Do(func() { c.closeErr = c.conn.Close() })
	return c.closeErr
}
