package rpc

import (
	"context"
	"net"
	"syscall"
)

// Peer is the process at the other end of a connection, as the kernel
// reports it (SO_PEERCRED, read once when the connection is accepted): the
// pid, uid and gid of the process that connected.
type Peer struct {
	PID, UID, GID int
}

type peerKey struct{}

// PeerFrom returns the peer of the connection a Handle call came from. ok
// is false when the credentials could not be read; every peer-checked
// method then refuses.
func PeerFrom(ctx context.Context) (Peer, bool) {
	p, ok := ctx.Value(peerKey{}).(Peer)
	return p, ok && p.PID > 0
}

// WithPeer returns ctx carrying p as the connection's peer: what the
// server does for every accepted connection, and how tests call Handle as
// a given process.
func WithPeer(ctx context.Context, p Peer) context.Context {
	return context.WithValue(ctx, peerKey{}, p)
}

// readPeer reads SO_PEERCRED of a unix socket connection.
func readPeer(nc net.Conn) (Peer, bool) {
	uc, ok := nc.(*net.UnixConn)
	if !ok {
		return Peer{}, false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return Peer{}, false
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || cerr != nil || cred == nil || cred.Pid <= 0 {
		return Peer{}, false
	}
	return Peer{PID: int(cred.Pid), UID: int(cred.Uid), GID: int(cred.Gid)}, true
}
