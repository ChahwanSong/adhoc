package flow

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// Readers of the integrated work (the reviewers, and the read tasks that
// depend on a write task) run in snapshots: detached worktrees of the
// flow branch at a fixed commit, next to the flow worktree. Merges go on
// in the flow worktree while they run, so a reader never sees a merge in
// progress (conflict markers, a resolver's half-done edits, later
// merges), and a git command it runs (`git status` takes the index lock)
// never collides with a merge.
//
// A reviewer's snapshot is the commit the verify command ran on, right
// after the task's merge, and is removed when the review ends. A read
// task's snapshot is the flow branch when the task starts; it stays until
// the flow is done (cleanTaskWorktrees), like the task worktrees, so its
// session can be resumed or promoted in the same directory (a snapshot
// made again has the same path). A person may work in it then, so it is
// never removed with changes or commits in it (ownSnapshot).

// snapshotSlug is the worktree name of task taskID's snapshot:
// flow-<flow>-<task>.v (task ids have no '.', so it is no task's
// worktree name), or a hashed form when that is too long.
func snapshotSlug(flowID, taskID string) string {
	if s := TaskSlug(flowID, taskID) + ".v"; gitx.ValidSlug(s) {
		return s
	}
	sum := sha1.Sum([]byte(taskID))
	return flowBranchSlugPref + flowID + "." + hex.EncodeToString(sum[:4]) + ".v"
}

// SnapshotDir is where task taskID of flow f has its snapshot, next to
// the flow worktree in either layout ("" when
// the flow has no flow worktree).
func SnapshotDir(f *store.Flow, taskID string) string {
	if f.Worktree == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(f.Worktree), snapshotSlug(f.ID, taskID))
}

// snapshots reports whether readers of the integrated work run in
// snapshots (a flow worktree exists; in place there is none).
func (r *run) snapshots() bool { return !r.inPlace && r.flow.Worktree != "" }

// ownSnapshot reports whether task id's snapshot is only ever used by
// the flow itself: a write task's is its reviewer's, which nobody else
// works in, so it is replaced and removed whatever is in it. A read
// task's snapshot is also where its promoted session runs (TaskDir): it
// is removed only when untouched, and a touched one is moved aside
// rather than replaced (gitx.AddSnapshot).
func (r *run) ownSnapshot(id string) bool { return r.task(id).Kind == KindWrite }

// snapshot makes (or remakes) task id's snapshot at commit and returns
// its path.
func (r *run) snapshot(ctx context.Context, id, commit string) (string, error) {
	p, kept, err := gitx.AddSnapshot(ctx, r.layout(), r.flow.Worktree, snapshotSlug(r.flow.ID, id), commit, r.ownSnapshot(id))
	if kept != "" {
		r.progress(id, "the earlier snapshot "+SnapshotDir(r.flow, id)+" had changes or commits made in it: moved to "+kept)
	}
	return p, err
}

// dropSnapshot removes task id's snapshot, if any; it reports a failure
// (a read task's snapshot that was touched is kept) as the task's
// progress.
func (r *run) dropSnapshot(id string) {
	p := SnapshotDir(r.flow, id)
	if p == "" {
		return
	}
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err := gitx.RemoveSnapshot(context.WithoutCancel(r.parent), p, r.ownSnapshot(id)); err != nil {
		r.progress(id, "cleanup: snapshot "+p+" kept: "+firstLine(err.Error()))
	}
}
