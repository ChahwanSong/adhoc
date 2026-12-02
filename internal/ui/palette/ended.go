package palette

// v0.10.5 palette entries for removing sessions: search aliases (so
// "삭제", "delete" or "remove" find Kill session), Remove ended sessions
// and the matcher's alias rule.

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
)

// Aliases of the kill, bulk-removal and restore items.
var (
	killAliases    = []string{"delete", "remove", "close", "kill", "삭제", "종료", "제거", "닫기", "지우기", "지움", "없애기"}
	endedAliases   = []string{"delete", "remove", "clean", "cleanup", "exited", "삭제", "정리", "종료", "지우기", "지움", "없애기"}
	restoreAliases = []string{"restore", "undo", "undelete", "reopen", "archive", "복원", "복구", "되살리기", "보관"}
	// v0.10.5: the sidebar width and quit items.
	widthAliases = []string{"width", "resize", "sidebar", "너비", "폭", "크기", "사이드바"}
	quitAliases  = []string{"quit", "exit", "shutdown", "stop all", "종료", "끝내기", "나가기"}
)

// maxEndedNames is how many names the bulk removal's confirmation lists.
const maxEndedNames = 10

// endedItems is "Remove ended sessions (<n>)" when n > 0 sessions have
// ended (Exited: claude is not running and was not suspended on purpose).
// It asks first, listing the names, then removes those still ended
// (session.killEnded); worktrees and conversations are kept.
func endedItems(s rpc.Snapshot, env Env, sep string) []Item {
	if env.Confirm == nil && env.ConfirmDetails == nil {
		return nil
	}
	var ids, names []string
	restorable, bg := 0, 0
	for _, v := range s.Sessions {
		if v.State == string(status.Exited) {
			ids = append(ids, v.ID)
			names = append(names, cleanLine(v.Name))
			switch form.KillRestoreOf(v) {
			case form.KillRestorable:
				restorable++
			case form.KillReattach:
				bg++
			}
		}
	}
	n := len(ids)
	if n == 0 {
		return nil
	}
	return []Item{{
		Kind:     KindAction,
		Title:    fmt.Sprintf("Remove ended sessions (%d)", n),
		Subtitle: "claude exited" + sep + "worktrees and conversations are kept",
		Aliases:  endedAliases,
		Run: func() error {
			question := fmt.Sprintf("Remove %d ended session%s?", n, pluralS(n))
			details := endedNames(names) + "\n" + endedNote(restorable, bg)
			var yes bool
			var err error
			if env.ConfirmDetails != nil {
				yes, err = env.ConfirmDetails(question, details)
			} else {
				yes, err = env.Confirm(question + "\n" + details)
			}
			if err != nil || !yes {
				return err
			}
			var res rpc.KillEndedResult
			if err := env.Call(rpc.MethodSessionKillEnded, rpc.KillEndedParams{IDs: ids}, &res); err != nil {
				return form.OldDaemonErr(rpc.MethodSessionKillEnded, err)
			}
			if len(res.Killed) == 0 && len(res.Skipped) > 0 {
				return errors.New("nothing removed: " + cleanLine(res.Skipped[0].Reason))
			}
			return nil
		},
	}}
}

// endedNote is what the bulk removal's confirmation says happens, with
// restorable of the sessions having a conversation to restore and bg of
// them attached to a Claude background session.
func endedNote(restorable, bg int) string {
	note := "Their claude is not running. They leave the list; worktrees are kept."
	if restorable > 0 {
		note += ` Conversations are kept (restore: "Restore killed session").`
	}
	if bg > 0 {
		note += " Background-attached ones are reattached from Claude background sessions."
	}
	return note
}

// endedNames lists the first maxEndedNames names, then "and <k> more".
func endedNames(names []string) string {
	if len(names) <= maxEndedNames {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:maxEndedNames], ", ") + fmt.Sprintf(" and %d more", len(names)-maxEndedNames)
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
