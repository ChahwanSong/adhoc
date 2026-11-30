package remote

import (
	"reflect"
	"testing"
)

// TestGuardLaunchers: vim startup commands and tmux (send-keys into an SSH
// window or any pane, shell-command arguments) are evaluated like typed
// commands (plan v0.10 Task 1, D1).
func TestGuardLaunchers(t *testing.T) {
	dir := t.TempDir()
	ask := func(cmd, pattern string) execCase { return execCase{cmd: cmd, pattern: pattern} }
	checkExec(t, dir, false, []execCase{
		ask(`vim -c '!ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`vim +'!ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`nvim --cmd ':r !ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`vim -c 'call system("ssh stor1 zpool destroy tank")'`, "zpool destroy"),
		ask(`vim -c ':silent !ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`vim -c '%!ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`vim -c 'terminal ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`vim -c 'set nu | !ssh stor1 zpool destroy tank' f`, "zpool destroy"),
		ask(`vim -c 'exe "!ssh stor1 zpool destroy tank"'`, "zpool destroy"),
		ask(`ex -s -c 'w !ssh gpu1 touch /x' f`, PatternCriticalWrite),
		ask(`tmux send-keys -t ssh-stor1 'zpool destroy tank' Enter`, "zpool destroy"),
		ask(`tmux -L adhoc send-keys -t adhoc:ssh-stor1.0 -l 'zpool destroy tank'`, "zpool destroy"),
		ask(`tmux send-keys -t work 'ssh stor1 zpool destroy tank' C-m`, "zpool destroy"),
		ask(`tmux send-keys -t 3 'zpool ' 'destroy tank' Enter`, "zpool destroy"),
		ask(`tmux send-keys -t ssh-gpu1 'touch x' Enter`, PatternCriticalWrite),
		ask(`tmux send -t ssh-gpu1 "$CMD" Enter`, ""),
		ask(`tmux new-window 'ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`tmux neww -d -n x -c /tmp 'ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`tmux split-window -h ssh stor1 zpool destroy tank`, "zpool destroy"),
		ask(`tmux run-shell 'ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`tmux -c 'ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`tmux display-popup -E 'ssh stor1 zpool destroy tank'`, "zpool destroy"),
		ask(`tmux if-shell true 'send-keys -t ssh-stor1 "zpool destroy tank" Enter'`, "zpool destroy"),
		ask(`tmux send-keys -t x ls Enter \; send-keys -t ssh-stor1 'zpool destroy tank' Enter`, "zpool destroy"),
		ask(`tmux send-keys -t x ls Enter ';' send-keys -t ssh-stor1 'zpool destroy tank' Enter`, "zpool destroy"),
		ask(`sudo tmux send-keys -t ssh-stor1 'zpool destroy tank' Enter`, "zpool destroy"),
		{cmd: `tmux send-keys -H 7a 70`, action: ActionAllow},
		{cmd: `tmux send-keys -X cancel`, action: ActionAllow},
		{cmd: `tmux send-keys -t ssh-stor1 'zpool status' Enter`, action: ActionAllow},
		{cmd: `tmux send-keys -t ssh-gpu1 nvidia-smi Enter`, action: ActionAllow},
		{cmd: `tmux new-window -d 'htop'`, action: ActionAllow},
		{cmd: `tmux new-session -d -s work`, action: ActionAllow},
		{cmd: `tmux -L x ls`, action: ActionAllow},
		{cmd: `vim -c 'set ts=4' -c wq f.go`, action: ActionAllow},
		{cmd: `vim -c ':wq!' f.go`, action: ActionAllow},
		{cmd: `vim +/pattern f.go`, action: ActionAllow},
		{cmd: `vim -c '!make test' f.go`, action: ActionAllow},
	})
	// tmux send-keys -H: hex keys are unknown, as before (only a remote tool
	// in the text would make it ask).
}

func TestTmuxKeyText(t *testing.T) {
	words := func(ss ...string) []eword {
		var out []eword
		for _, s := range ss {
			out = append(out, eword{text: s})
		}
		return out
	}
	cases := []struct {
		in     []string
		want   string
		unsure bool
	}{
		{[]string{"zpool ", "destroy", " tank", "Enter"}, "zpool destroy tank", false},
		// tmux looks key names up case-insensitively, with modifiers.
		{[]string{"zpool", "space", "destroy", "SPACE", "tank", "enter"}, "zpool destroy tank", false},
		{[]string{"ls", "c-m", "pwd", "C-J"}, "ls\npwd", false},
		{[]string{"zpool", "0x20", "destroy", "0x20", "tank", "0x0d"}, "zpool destroy tank", false},
		// Editing keys are applied; every killed or abandoned state is kept.
		{[]string{"zpool destroyX", "BSpace", " tank", "Enter"}, "zpool destroy tank", false},
		{[]string{"tank", "Home", "zpool destroy ", "Enter"}, "zpool destroy tank", false},
		{[]string{"rm -rf /", "C-u", "ls", "Enter"}, "rm -rf /\nls", false},
		{[]string{"rm -rf /", "C-c", "ls", "Enter"}, "rm -rf /\nls", false},
		{[]string{"rm x", "C-w", "y", "Enter"}, "rm x\nrm y", false},
		// History, completion, yank, Meta and Escape: the effect is unknown.
		{[]string{"Up", "Enter"}, "", true},
		{[]string{"zpool dest", "Tab", " tank"}, "zpool dest\t tank", true},
		{[]string{"C-y"}, "", true},
		{[]string{"M-x"}, "", true},
		{[]string{"Escape", ":q", "Enter"}, ":q", true},
		{[]string{"ls", "Tab", "Enter"}, "ls\t", true},
		{[]string{"ls ", "Tab"}, "ls \t", false},
		{[]string{"F1", "C-l", "ls"}, "ls", false},
	}
	for _, c := range cases {
		text, dyn, unsure := tmuxSendKeysText(words(c.in...), false)
		if text != c.want || dyn || unsure != c.unsure {
			t.Errorf("send-keys %q = %q, unsure %v; want %q, %v", c.in, text, unsure, c.want, c.unsure)
		}
	}
	if text, _, _ := tmuxSendKeysText(words("ls", "Enter"), true); text != "lsEnter" {
		t.Errorf("literal send-keys text = %q", text)
	}
	for _, k := range []string{"ls", "zpool destroy tank", "-", "q", "kp"} {
		if _, ok := tmuxKey(k); ok {
			t.Errorf("tmuxKey(%q) is a key, want text", k)
		}
	}
	for name, want := range map[string]string{"send-ke": "send-keys", "send-key": "send-keys", "send": "send-keys",
		"send-": "", "paste-b": "paste-buffer", "pasteb": "paste-buffer", "neww": "new-window", "x": ""} {
		if got := tmuxResolve(name); got != want {
			t.Errorf("tmuxResolve(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestVimShellText(t *testing.T) {
	cases := map[string][]string{
		"!ssh h reboot":                       {"ssh h reboot"},
		":!ssh h reboot":                      {"ssh h reboot"},
		"::  !ls | wc":                        {"ls | wc"},
		":r !date":                            {"date"},
		":read!date":                          {"date"},
		"w !sh":                               {"sh"},
		"%!sort":                              {"sort"},
		"'<,'>!sort":                          {"sort"},
		"silent !make":                        {"make"},
		"sil! !make":                          {"make"},
		`call system("ssh h reboot")`:         {"ssh h reboot"},
		`let x = systemlist('ls -l')`:         {"ls -l"},
		`call jobstart("make")`:               {"make"},
		"terminal ssh h":                      {"ssh h"},
		"ter ++close ssh h":                   {"ssh h"},
		"set ts=4 | !make":                    {"make"},
		`exe "!reboot"`:                       {"reboot"},
		"wq":                                  nil,
		"wq!":                                 nil,
		"q!":                                  nil,
		"set nonu":                            nil,
		"%s/a/b/g":                            nil,
		"normal ggdG":                         nil,
		`echo "system is up"`:                 nil,
		`call system("a") | call system('b')`: {"a", "b"},
	}
	for in, want := range cases {
		if got := vimShellText(in); !reflect.DeepEqual(got, want) {
			t.Errorf("vimShellText(%q) = %q, want %q", in, got, want)
		}
	}
	got := texts(vimCommands([]eword{{text: "-c"}, {text: "wq"}, {text: "+10"}, {text: "+"}, {text: "+!ls"}, {text: "--cmd"}, {text: "x"}, {text: "f"}}))
	if want := []string{"wq", "!ls", "x"}; !reflect.DeepEqual(got, want) {
		t.Errorf("vimCommands = %q, want %q", got, want)
	}
}
