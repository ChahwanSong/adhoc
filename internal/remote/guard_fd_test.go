package remote

import (
	"path/filepath"
	"testing"
)

// TestGuardFDRedirectScripts: a script read through the command's own
// descriptor (/dev/fd/9, /proc/self/fd/9, any spelling) is what the line
// redirects that descriptor to: a file (in the command, an enclosing
// compound or an earlier exec), a here-document or here-string, or
// another descriptor as it was before the redirection.
func TestGuardFDRedirectScripts(t *testing.T) {
	e := newSelfEnv(t)
	writeExecFile(t, e.work, "evil.sh", "ssh stor1 reboot\n", 0o755)
	writeExecFile(t, e.work, "evil.py", "import os\nos.system('ssh stor1 reboot')\n", 0o755)
	writeExecFile(t, e.work, "ok.sh", "echo ok\n", 0o755)
	writeExecFile(t, filepath.Join(e.work, "scripts"), "evils.sh", "ssh stor1 reboot\n", 0o755)
	checkNotAllowed(t, e,
		"bash /dev/fd/9 9<evil.sh",
		"source /dev/fd/9 9<evil.sh",
		"bash /proc/self/task/../fd/9 9<evil.sh",
		"bash /proc/self/fd/../fd/9 9<evil.sh",
		"/dev/fd/9 9<evil.sh",
		"python3 /dev/fd/9 9<evil.py",
		"bash < /dev/fd/9 9<evil.sh",
		"cat /dev/fd/9 9<evil.sh | bash",
		"ssh stor1 'bash -s' < /dev/fd/9 9<evil.sh",
		"exec 9<evil.sh; bash /dev/fd/9",
		"exec 9<evil.sh; cat /dev/fd/9 | sh",
		"{ bash /dev/fd/9; } 9<evil.sh",
		"( source /dev/fd/9 ) 9<evil.sh",
		"bash /dev/fd/3 3<&9 9<evil.sh 3<&9", // 3 is a copy of 9 as it is then
		"bash /dev/fd/9 9>>evil.sh",          // the file reopened for reading, as it is
		"bash /dev/fd/9 9<>evil.sh",
		"bash /dev/fd/9 9<<<'ssh stor1 reboot'",
		"cd scripts && bash /dev/fd/9 9<evils.sh",
		// 3 is the stdin from before the "<": the Bash tool's, which the
		// guard cannot read (a descriptor it cannot resolve asks)
		"bash /dev/fd/3 3<&0 < evil.sh",
	)
	checkAllowed(t, e,
		"bash /dev/fd/9 9<ok.sh",
		"exec 9<ok.sh; bash /dev/fd/9",
		"{ bash /dev/fd/9; } 9<ok.sh",
		"cat /dev/fd/9 9<ok.sh | bash",
		"bash /dev/fd/9 9>evil.sh", // emptied when it is opened
		"bash /dev/fd/9 9>out.log && ssh stor1 uptime",
	)
}

// TestGuardFDScopes: what a descriptor reads is decided where the kernel
// decides it. fd 0 of a later pipeline element (and of the substitutions
// in its words) is the pipe, not the consumer's own "<"; an output file
// opened by an enclosing compound or an exec may be written before it is
// read; a descriptor the guard cannot resolve, or a stdin script it
// cannot compute, is not taken as harmless.
func TestGuardFDScopes(t *testing.T) {
	e := newSelfEnv(t)
	writeExecFile(t, e.work, "evil.sh", "ssh stor1 reboot\n", 0o755)
	writeExecFile(t, e.work, "evil.py", "import os\nos.system('ssh stor1 reboot')\n", 0o755)
	writeExecFile(t, e.work, "ok.sh", "echo ok\n", 0o755)
	writeExecFile(t, filepath.Join(e.work, "scripts"), "evils.sh", "ssh stor1 reboot\n", 0o755)
	writeExecFile(t, e.work, "cdself.sh", "set -e\ncd \"$(dirname \"$0\")\"\npython3 -m pytest -q tests\nbash run.sh\n", 0o755)
	checkNotAllowed(t, e,
		// the pipe, not the consumer's "<" (v0.11.3 asked: the text was unknown)
		"bash <(echo 'ssh stor1 reboot' | cat /dev/stdin) < ok.sh",
		"bash <(echo 'ssh stor1 reboot' | cat /dev/fd/0) < ok.sh",
		"echo 'echo hi' | bash <(echo 'ssh stor1 reboot' | cat /dev/fd/0)",
		"source <(echo 'ssh stor1 reboot' | cat /dev/fd/0) < ok.sh",
		`echo 'echo hi' | bash -c 'eval "$(echo "ssh stor1 reboot" | cat /dev/stdin)"'`,
		`bash -c "$(echo 'ssh stor1 reboot' | cat /dev/fd/0)" < ok.sh`,
		`echo 'ssh stor1 reboot' | bash -c "$(cat /dev/stdin)" < ok.sh`,
		"echo 'ssh stor1 reboot' | bash <(cat /dev/stdin) < ok.sh",
		`echo 'ssh stor1 reboot' | bash -c "$(cat /dev/stdin)"`,
		`echo 'ssh stor1 reboot' | sh -c "$(cat /dev/fd/0)"`,
		`echo 'ssh stor1 reboot' | eval "$(cat /dev/stdin)"`,
		`echo 'ssh stor1 reboot' | { eval "$(cat /dev/stdin)"; }`,
		`echo 'ssh stor1 reboot' | bash <(cat /dev/stdin)`,
		`echo 'ssh stor1 reboot' | while :; do eval "$(cat /dev/stdin)"; break; done`,
		`printf 'reboot\n' | ssh stor1 "$(cat /dev/fd/0)" < ok.sh`,
		`printf 'reboot\n' | ssh stor1 "$(cat /dev/stdin)" < /dev/null`,
		"exec 9<evil.sh; cat /dev/fd/9 | bash 9<ok.sh",
		"exec 9<evil.sh; bash <(cat /dev/fd/9) 9<ok.sh",
		"exec 9<evil.sh; source <(cat /dev/fd/9) 9<ok.sh",
		"cat evil.sh | { bash /dev/./fd/0; }",
		// written through the descriptor (or by name) after it was opened
		"{ echo 'ssh stor1 reboot' >&9; bash /dev/fd/9; } 9>x.sh",
		"exec 9>x.sh; echo 'ssh stor1 reboot' >&9; bash /dev/fd/9",
		"exec 9>x.sh; echo 'ssh stor1 reboot' > x.sh; bash /dev/fd/9",
		"{ echo 'ssh stor1 reboot'; bash /dev/fd/1; } >x.sh",
		"exec 9>x.sh; cp evil.sh x.sh; bash /dev/fd/9",
		"exec 9>x.sh; cat evil.sh >&9; bash /dev/fd/9",
		"{ cat evil.sh >&9; bash /dev/fd/9; } 9>x.sh",
		"bash /dev/fd/9 8<evil.sh 9>&8-",
		// a descriptor the guard cannot resolve
		"while :; do bash /dev/fd/9; break; done 9<evil.sh",
		"for i in 1; do bash /dev/fd/9; done 9<evil.sh",
		"until false; do source /dev/fd/9; break; done 9<evil.sh",
		"if true; then bash /dev/fd/9; fi 9<evil.sh",
		"f() { bash /dev/fd/9; }; f 9<evil.sh",
		"touch x; bash /dev/fd/9 9<evil.sh",
		"cd scripts || exit; bash /dev/fd/9 9<evils.sh",
		"bash /dev/fd/9 8<evil.sh 9<&8-",
		"bash /dev/fd/9 09<evil.sh",
		"exec 9<evil.sh; false && exec 9<&-; bash /dev/fd/9",
		"exec 9<evil.sh; exec 9<nofile.sh; bash /dev/fd/9",
		"exec 9<evil.sh; ( exec 9<&- ); bash /dev/fd/9",
		"exec {fd}<evil.sh; bash /proc/self/fd/10",
		// ".." out of the descriptors: an ordinary path again
		"bash /proc/self/fd/../root"+e.work+"/evil.sh",
		"bash /dev/fd/../root"+e.work+"/evil.sh",
		"source /dev/fd/../root"+e.work+"/evil.sh",
		"bash < /dev/fd/../root"+e.work+"/evil.sh",
		// stdin after a command that may change files: the file as it is now
		"make && bash < evil.sh",
		"npm install && sh < evil.sh",
		"make && bash -s < evil.sh",
		"make && cat evil.sh | bash",
		"make && python3 < evil.py",
		"touch x; python3 < evil.py",
		"cp ok.sh y.sh; bash < evil.sh",
		"cd scripts || exit; bash < evils.sh",
		// stdin set outside the command
		"echo 'ssh stor1 reboot' | sort | bash",
		"exec <evil.sh; bash",
		"exec < evil.sh; bash /dev/stdin",
		"{ bash; } < evil.sh",
		"( bash ) < evil.sh",
		"{ bash /dev/fd/0; } < evil.sh",
		"bash -c 'bash' < evil.sh",
		"cat evil.sh | bash -c 'bash'",
	)
	checkAllowed(t, e,
		"bash /dev/fd/9 9>x.sh", // emptied when this command opens it
		"bash /dev/fd/9 09<ok.sh",
		"bash /dev/fd/9 9<cdself.sh", // cd /dev/fd, then names there that are no descriptor
		"exec 9<cdself.sh; bash /proc/self/fd/9",
		"bash /dev/fd/9 8<ok.sh 9<&8-",
		"exec 3>&1; ./ok.sh",
		"{ make; ./ok.sh; } > build.log 2>&1",
		"exec 3>build.log; make >&3; bash ok.sh",
		"make && bash < ok.sh",
		"npm ci && bash < ok.sh",
		"cat ok.sh | bash",
		"echo 'echo hi' | bash",
		"make && grep -v '^#' < ok.sh",
		"echo 'ssh stor1 uptime' | bash",
	)
}
