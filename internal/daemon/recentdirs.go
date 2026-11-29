package daemon

// session.recentDirs: the directories sessions ran in, ranked by frecency
// (how many sessions used a directory, weighted by how recently each was
// active), for the new-session form's recent list and the palette.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// dirUse is one session's use of a directory: its cwd and the latest of
// its creation and last activity.
type dirUse struct {
	path string
	at   time.Time
}

// frecencyWeight is the score one use contributes, decaying with its age
// (zoxide-style buckets: the last hour counts 4x a use from last week).
func frecencyWeight(age time.Duration) float64 {
	switch {
	case age < time.Hour:
		return 4
	case age < 24*time.Hour:
		return 2
	case age < 7*24*time.Hour:
		return 1
	case age < 30*24*time.Hour:
		return 0.5
	}
	return 0.25
}

// rankDirs folds uses into one entry per directory, ranked by score, then
// latest use, then path, and keeps the first limit directories for which
// exists holds (exists is asked in rank order, at most once per path).
func rankDirs(uses []dirUse, now time.Time, limit int, exists func(string) bool) []rpc.RecentDir {
	byPath := map[string]*rpc.RecentDir{}
	for _, u := range uses {
		if u.path == "" || !filepath.IsAbs(u.path) {
			continue
		}
		p := filepath.Clean(u.path)
		d := byPath[p]
		if d == nil {
			d = &rpc.RecentDir{Path: p}
			byPath[p] = d
		}
		d.Uses++
		d.Score += frecencyWeight(now.Sub(u.at))
		if u.at.After(d.Last) {
			d.Last = u.at
		}
	}
	all := make([]rpc.RecentDir, 0, len(byPath))
	for _, d := range byPath {
		all = append(all, *d)
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if !a.Last.Equal(b.Last) {
			return a.Last.After(b.Last)
		}
		return a.Path < b.Path
	})
	out := make([]rpc.RecentDir, 0, min(limit, len(all)))
	for _, d := range all {
		if len(out) == limit {
			break
		}
		if exists(d.Path) {
			out = append(out, d)
		}
	}
	return out
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// recentDirs answers session.recentDirs. Live sessions are read from
// memory (their activity time is newer than the store row); archived ones
// from the store. Neither the store read nor the stat calls hold d.mu.
func (d *Daemon) recentDirs(ctx context.Context, params []byte) (rpc.RecentDirsResult, error) {
	p, err := decode[rpc.RecentDirsParams](params)
	if err != nil {
		return rpc.RecentDirsResult{}, err
	}
	limit := p.Limit
	if limit <= 0 {
		limit = rpc.DefaultRecentDirs
	}
	limit = min(limit, rpc.MaxRecentDirs)

	d.mu.Lock()
	if !d.ready {
		d.mu.Unlock()
		return rpc.RecentDirsResult{}, errors.New("daemon is not running")
	}
	live := make(map[string]bool, len(d.sessions))
	uses := make([]dirUse, 0, len(d.sessions))
	for _, s := range d.sessions {
		live[s.rec.ID] = true
		uses = append(uses, dirUse{s.rec.Cwd, latest(s.rec.CreatedAt, s.info.Since)})
	}
	d.mu.Unlock()

	rows, err := d.st.ListSessions(ctx, true)
	if err != nil {
		return rpc.RecentDirsResult{}, err
	}
	for _, r := range rows {
		if !live[r.ID] {
			uses = append(uses, dirUse{r.Cwd, latest(r.CreatedAt, r.LastActiveAt)})
		}
	}
	return rpc.RecentDirsResult{Dirs: rankDirs(uses, time.Now(), limit, isDir)}, nil
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
