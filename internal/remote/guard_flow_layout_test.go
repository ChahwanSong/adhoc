package remote

import "testing"

// TestGuardFlowWorktreeLayouts (v0.10 D4): a flow worker protects the
// other flow and task worktrees in both layouts. In the in-repository
// layout they lie under .adhoc (protectedDir); under the worktree root
// they lie outside the worker's directory (the outside-cwd rules). The
// worker's own worktree stays its own in both.
func TestGuardFlowWorktreeLayouts(t *testing.T) {
	const root = "/home/u/.local/share/adhoc/worktrees/repo-0123abcd"
	for _, c := range []struct {
		name, cwd, sibling string
	}{
		{"legacy", "/home/u/repo/.adhoc/worktrees/flow-x-t", "/home/u/repo/.adhoc/worktrees/flow-x-a"},
		{"root", root + "/flow-x-t", root + "/flow-x-a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := CheckOptions{Unattended: true, Flow: true, Cwd: c.cwd}
			for _, cmd := range []string{
				"rm -rf " + c.sibling,
				"rm -rf ../flow-x-a",
				"rm -rf ../flow-x",
				"rm -rf ..",
				"git -C " + c.sibling + " reset --hard",
				"cd " + c.sibling + " && git clean -fdx",
				"find .. -name '*.go' -delete",
			} {
				if d := CheckWith(cmd, nil, o); d.Action != ActionDeny {
					t.Errorf("%q in %s -> %s (%s), want deny", cmd, c.cwd, d.Action, d.Reason)
				}
			}
			for _, cmd := range []string{
				"rm -rf build",
				"rm -rf " + c.cwd + "/build",
				"git status",
				"git commit -m wip",
			} {
				if d := CheckWith(cmd, nil, o); d.Action != ActionAllow {
					t.Errorf("%q in %s -> %s (%s), want allow", cmd, c.cwd, d.Action, d.Reason)
				}
			}
		})
	}
	// In place, the worker runs in the base checkout: the in-repository
	// worktrees under .adhoc are protected, and so are those under the
	// root (outside the checkout).
	o := CheckOptions{Unattended: true, Flow: true, Cwd: "/home/u/repo"}
	for _, cmd := range []string{
		"rm -rf .adhoc",
		"rm -rf .adhoc/worktrees/flow-y",
		"rm -rf " + root,
		"rm -rf " + root + "/flow-x-a",
	} {
		if d := CheckWith(cmd, nil, o); d.Action != ActionDeny {
			t.Errorf("in place: %q -> %s (%s), want deny", cmd, d.Action, d.Reason)
		}
	}
}
