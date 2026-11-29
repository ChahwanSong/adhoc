package remote

import (
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// TestGuardFlowLocal: in a flow worker (CheckOptions.Flow) the guard
// denies destructive local commands and commands that run another
// program the guard cannot see (spec §6.6(b) Q2 "hook deny always");
// ordinary work stays allowed, and interactive sessions are unaffected.
func TestGuardFlowLocal(t *testing.T) {
	cwd := "/home/u/repo/.adhoc/worktrees/flow-x-t"
	deny := []string{
		"rm -rf ~",
		"rm -rf ~/src",
		"rm -rf /",
		"rm -fr /home/u/other",
		"rm -r -f ../../",
		"rm -rf .",
		"rm -rf *",
		"rm -rf .git",
		"rm ~/.bashrc",
		"rm -rf $HOME/x",
		"sudo rm -rf /var/lib",
		"timeout 5 rm --recursive --force /etc",
		"echo ~ | xargs rm -rf",
		"cd /tmp && rm -rf build",
		"rm --no-preserve-root -rf /",
		"git reset --hard",
		"git -C /home/u/repo reset --hard HEAD~3",
		"git clean -fdx",
		"git checkout -- .",
		"git switch main",
		"git restore src/a.go",
		"git push origin main",
		"git push --force",
		"git branch -D adhoc/flow-x",
		"git worktree remove --force x",
		"git stash",
		"git merge --abort",
		"git rebase -i HEAD~2",
		"git config core.hooksPath /tmp/h",
		"git -c core.pager='sh -c id' log",
		"git difftool --no-prompt --extcmd='touch /tmp/x' f.txt",
		"git difftool -y -x 'ssh gpu01 reboot' f.txt",
		"git diff --output=/home/u/.bashrc",
		"git diff --ext-diff",
		"go test -exec 'ssh gpu01 reboot' ./...",
		"go build -toolexec='ssh gpu01 reboot' ./...",
		"go vet -toolexec=/tmp/x ./...",
		"tmux kill-server",
		"tmux -L adhoc send-keys -t 1 'rm -rf ~' Enter",
		"pkill claude",
		"killall -9 claude",
		"kill -9 -1",
		"dd if=/dev/zero of=/dev/sda",
		"mkfs.ext4 /dev/sdb1",
		"chmod -R 777 /",
		"find / -name x -delete",
		"shutdown -h now",
		"bash -c 'rm -rf ~'",
		"echo $(rm -rf ~)",
		"x=1; eval \"rm -rf /\"",
		"cat > /dev/sda < /dev/zero",
	}
	allow := []string{
		"rm -rf build",
		"rm -f a.txt b.txt",
		"rm -rf ./dist node_modules",
		"rm " + cwd + "/tmp.txt",
		"git status",
		"git status --short",
		"git diff",
		"git diff --stat HEAD~1",
		"git log --oneline -5",
		"git show HEAD:README.md",
		"git add -A",
		"git commit -m wip",
		"git branch",
		"git branch --list",
		"git worktree list",
		"git config --get user.name",
		"git restore --staged a.go",
		"git clean -n",
		"go test ./...",
		"go build ./...",
		"go vet ./...",
		"make test",
		"npm test",
		"ls -la",
		"chmod +x run.sh",
		"chmod -R u+w build",
		"find . -name '*.o' -delete",
		"mkdir -p out && cp a b",
		"kill 12345",
	}
	o := CheckOptions{Unattended: true, Flow: true, Cwd: cwd}
	for _, c := range deny {
		d := CheckWith(c, nil, o)
		if d.Action != ActionDeny {
			t.Errorf("flow: %q -> %s (%s), want deny", c, d.Action, d.Reason)
			continue
		}
		if !strings.Contains(d.Reason, "adhoc guard") || strings.Contains(d.Reason, "\n") {
			t.Errorf("flow: %q reason %q", c, d.Reason)
		}
	}
	for _, c := range allow {
		if d := CheckWith(c, nil, o); d.Action != ActionAllow {
			t.Errorf("flow: %q -> %s (%s), want allow", c, d.Action, d.Reason)
		}
	}
	// The reason says it is a flow rule no approval lifts.
	if d := CheckWith("git reset --hard", nil, o); !strings.Contains(d.Reason, "flow worker") || d.Pattern != PatternLocal+"git reset --hard" {
		t.Errorf("reason = %q pattern %q", d.Reason, d.Pattern)
	}
	// Outside flows, local commands stay the user's business.
	for _, c := range []string{"rm -rf ~", "git reset --hard", "tmux kill-server"} {
		if d := CheckWith(c, nil, CheckOptions{Unattended: true, Cwd: cwd}); d.Action != ActionAllow {
			t.Errorf("non-flow: %q -> %s", c, d.Action)
		}
		if d := Check(c, nil, false, config.Guard{}); d.Action != ActionAllow {
			t.Errorf("interactive: %q -> %s", c, d.Action)
		}
	}
	// A remote danger is still found in a flow.
	if d := CheckWith("ssh gpu01 reboot", nil, o); d.Action != ActionDeny || strings.HasPrefix(d.Pattern, PatternLocal) {
		t.Errorf("remote in a flow = %+v", d)
	}
	// Unparseable text with a destructive part is denied by the fallback.
	if d := CheckWith("rm -rf ~ 'unterminated", nil, o); d.Action != ActionDeny {
		t.Errorf("unparseable = %+v", d)
	}
}

// TestGuardFlowLocalBypasses: the re-review's bypasses of the flow rules
// (rm through xargs or find -exec, find options before the start path,
// env -C, $VAR operands, abbreviated git options, plumbing, .adhoc in an
// in-place flow, make/go/npm aimed at other directories).
func TestGuardFlowLocalBypasses(t *testing.T) {
	cwd := "/home/u/repo/.adhoc/worktrees/flow-x-t"
	deny := []string{
		"find ~ -type f -print0 | xargs -0 rm -f",
		"find / -type f -exec rm -f {} +",
		"find ~ -type f -exec rm {} \\;",
		"find ~ -exec rm -rf {} +",
		"find / -name '*.go' -exec rm {} \\;",
		"ls ~ | xargs rm",
		"xargs rm < list.txt",
		"find -L ~ -delete",
		"find -H /home/u -name x -delete",
		"env -C /home/u rm -rf src",
		"env --chdir=/home/u rm -rf src",
		`rm -f "$HOME/.bashrc"`,
		"rm -f $HOME/.bashrc",
		"unlink ~/.bashrc",
		"truncate -s0 ~/x",
		"rsync -a --delete empty/ ~/",
		"rm",
		"git reset --har HEAD~1",
		"git reset --mer",
		"git restore --staged --work .",
		"git restore -S --worktre .",
		"git restore -SW .",
		"git branch --del --forc adhoc/flow-x-a",
		"git branch --edit-description",
		"git read-tree --reset -u HEAD",
		"git read-tree -u --reset HEAD",
		"git checkout-index -f -a",
		"git checkout-index -a -f",
		"git diff --outp=/home/u/.bashrc",
		"rm -rf .adhoc",
		"rm -rf .adhoc/worktrees/flow-y",
		"rm -rf ./.git/objects",
		"make -C /home/u clean",
		"make --directory=/home/u clean",
		"make -f ../other/Makefile distclean",
		"go test -C /home/u/other ./...",
		"npm test --prefix /home/u/other",
	}
	allow := []string{
		"find . -name '*.o' -exec rm {} +",
		"find src -type f -exec sed -i s/a/b/ {} +",
		"echo a.txt | xargs rm",
		"rm " + cwd + "/tmp.txt",
		"rm -rf " + cwd + "/build",
		"rsync -a src/ out/",
		"rsync -a --delete src/ out/",
		"git restore --staged a.go",
		"git branch --list",
		"git branch --merged",
		"git diff --exit-code",
		"make -C sub test",
		"go test ./...",
		"npm test",
	}
	o := CheckOptions{Unattended: true, Flow: true, Cwd: cwd}
	for _, c := range deny {
		if d := CheckWith(c, nil, o); d.Action != ActionDeny {
			t.Errorf("flow: %q -> %s (%s), want deny", c, d.Action, d.Reason)
		}
	}
	for _, c := range allow {
		if d := CheckWith(c, nil, o); d.Action != ActionAllow {
			t.Errorf("flow: %q -> %s (%s), want allow", c, d.Action, d.Reason)
		}
	}
	if adhocDir != ".adhoc" {
		t.Errorf("adhocDir = %q", adhocDir)
	}
}
