#!/usr/bin/env bash
# Smoke test against the REAL claude CLI (optional; costs a few haiku tokens).
#
# It starts an isolated adhoc (own ADHOC_HOME, tmux socket adhoc-smoke-*) and
# creates one session with a haiku profile (permission_mode "default") in
# SMOKE_CWD, then runs two turns, following the state via `adhoc list --json`:
#
#  1. a plain reply: asks for "OK" and waits for working -> done/idle;
#  2. a permission prompt: asks claude to run `touch smoke-perm.txt` in the
#     session directory, waits for needs_input, checks that the screen shows
#     claude's permission dialog with "1. Yes" highlighted, approves it with
#     Enter (sent to the session pane), waits for done/idle, checks that the
#     file was created and deletes it.
#
# Finally it checks that the adhoc plugin's hooks reached the daemon (`adhoc
# events`), prints PASS and kills its own tmux server. It never touches the
# socket "adhoc" or the default tmux server, and answers no other dialog: a
# trust or settings dialog fails the test, because accepting one would write
# to ~/.claude.json. The session directory must already be trusted in claude:
# either trusted itself, or a non-git directory under a trusted one (claude
# does not look above a git root, so a repository or worktree under a
# trusted parent still asks). smoke-perm.txt must not exist there.
#
# With --recovery it runs the reboot-recovery scenario instead (plan v0.3
# Task 4). claude is asked to run a 25 s sleep and then reply DONE. The
# sleep is `python3 -c 'import time; time.sleep(25)'`, because claude's Bash
# tool refuses a standalone `sleep N` (it suggests Monitor instead). The
# session runs in permission mode SMOKE_RECOVERY_MODE (default
# bypassPermissions): the resume prompt asks claude to check git status and
# its intermediate output, and a permission prompt for those commands would
# block the resumed turn. bypassPermissions needs claude's one-time bypass
# warning accepted already (skipDangerousModePermissionPrompt); the script
# never answers it. The sleep command is also pre-approved (--allowedTools)
# for other modes. Once the Bash tool runs (the
# PreToolUse hook) and a few seconds pass, the script kills ITS OWN tmux
# server, so claude and the daemon die with it as on a reboot or a WSL
# shutdown. It then runs `adhoc --no-attach` again and checks that the
# daemon's restore relaunched the session in a new pane with
# `--resume <uuid>` and the resume prompt as the last argument (read from the
# claude process's /proc/<pid>/cmdline), that restore and launch events were
# recorded, and that the resumed claude finishes a turn (working ->
# done/idle) whose transcript mentions DONE or the interruption. The
# transcript under ~/.claude is only read, never written.
#
# Usage: scripts/smoke-real.sh [--recovery]
# Environment:
#   ADHOC_BIN          adhoc binary (default: <repo>/bin/adhoc; run `make build`)
#   SMOKE_CWD          session directory (default: the repository root; see above)
#   SMOKE_TIMEOUT      seconds to wait for each reply (default: 120)
#   SMOKE_KEEP=1       keep the temp ADHOC_HOME (logs, db) after the run
#   SMOKE_RECOVERY_MODE  permission mode of the --recovery session
#                      (default: bypassPermissions; see above)
set -euo pipefail

recovery=0
for arg in "$@"; do
	case $arg in
	--recovery) recovery=1 ;;
	*)
		printf 'smoke: unknown argument %s (usage: scripts/smoke-real.sh [--recovery])\n' "$arg" >&2
		exit 2
		;;
	esac
done

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
adhoc=${ADHOC_BIN:-"$root/bin/adhoc"}
cwd=${SMOKE_CWD:-"$root"}
reply_timeout=${SMOKE_TIMEOUT:-120}
name=smoke
prompt="Reply with the single word OK"
perm_name=smoke-perm.txt
sleep_cmd="python3 -c 'import time; time.sleep(25)'" # --recovery
perm_prompt="Use the Bash tool to run exactly this command in the current directory, then reply DONE: touch $perm_name"

log() { printf 'smoke: %s\n' "$*"; }
# clip TEXT prints TEXT on one line, cut to 200 characters (not bytes).
clip() {
	local LC_ALL=C.UTF-8 s=${1//$'\n'/ }
	printf '%s' "${s:0:200}"
}
fail() {
	printf 'smoke: FAIL: %s\n' "$*" >&2
	if [[ -n ${pane:-} ]]; then
		printf -- '--- session screen ---\n' >&2
		tm capture-pane -p -t "$pane" >&2 || true
		printf -- '----------------------\n' >&2
	fi
	exit 1
}

[[ -x $adhoc ]] || fail "adhoc binary not found at $adhoc (run 'make build' or set ADHOC_BIN)"
command -v tmux >/dev/null || fail "tmux is not installed"
command -v claude >/dev/null || fail "claude is not on PATH"
command -v timeout >/dev/null || fail "timeout (coreutils) is required"
[[ -d $cwd ]] || fail "session directory $cwd does not exist"
cwd=$(cd "$cwd" && pwd)
perm_file="$cwd/$perm_name"
((recovery)) || [[ ! -e $perm_file ]] || fail "$perm_file already exists; remove it first (the permission scenario creates and deletes it)"
if command -v jq >/dev/null; then
	json_tool=jq
elif command -v python3 >/dev/null; then
	json_tool=python3
else
	fail "jq or python3 is required to read 'adhoc list --json'"
fi

socket="adhoc-smoke-$$-$RANDOM"
[[ $socket == adhoc-smoke-* ]] || fail "refusing to use socket $socket"
home=$(mktemp -d "${TMPDIR:-/tmp}/adhoc-smoke.XXXXXX")
pane=""
perm_sent=0 # the permission prompt was sent, so $perm_file is ours

# Every tmux call names our socket and is killed if the server hangs.
tm() { timeout -s KILL 5 tmux -L "$socket" "$@"; }

# claude_proc PANE prints the pid of the claude process in PANE: the pane's
# process or, when a shell runs it, the first descendant whose command line
# has --resume or --session-id.
claude_proc() {
	local queue next pid kids
	queue=$(tm display-message -p -t "$1" '#{pane_pid}') || return 1
	for _ in 1 2 3 4; do
		next=""
		for pid in $queue; do
			if tr '\0' '\n' <"/proc/$pid/cmdline" 2>/dev/null | grep -qxE -- '--resume|--session-id'; then
				printf '%s\n' "$pid"
				return 0
			fi
			kids=$(cat /proc/"$pid"/task/*/children 2>/dev/null || true)
			next="$next $kids"
		done
		queue=$next
	done
	return 1
}

cleanup() {
	local rc=$? sock="" pids="" p pid
	if tm has-session 2>/dev/null; then
		sock=$(tm display-message -p '#{socket_path}' 2>/dev/null || true)
		for p in $(tm list-panes -a -F '#{pane_id}' 2>/dev/null || true); do
			pid=$(claude_proc "$p" || true)
			pids="$pids $pid"
		done
		tm kill-server 2>/dev/null || true
	fi
	# claude takes a moment to exit after the hangup (SessionEnd hooks).
	for pid in $pids; do
		for _ in $(seq 40); do
			kill -0 "$pid" 2>/dev/null || break
			sleep 0.25
		done
	done
	# tmux 3.4 does not always unlink its socket on kill-server.
	if [[ -n $sock && $sock == */"$socket" ]]; then
		rm -f "$sock"
	fi
	# It did not exist before the run (checked above).
	if ((perm_sent)); then
		rm -f "$perm_file"
	fi
	if [[ ${SMOKE_KEEP:-0} == 1 || $rc -ne 0 ]]; then
		log "kept ADHOC_HOME at $home"
	else
		rm -rf "$home"
	fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# Isolate adhoc. Real claude and the real ~/.claude (read-only for adhoc) are
# used on purpose, so drop overrides a developer may have exported for e2e.
export ADHOC_HOME="$home" ADHOC_SOCKET="$socket"
unset ADHOC_CONFIG ADHOC_CLAUDE ADHOC_CLAUDE_HOME TMUX TMUX_PANE

mkdir -p "$home/config"
perm_mode=default
if ((recovery)); then
	perm_mode=${SMOKE_RECOVERY_MODE:-bypassPermissions}
fi
[[ $perm_mode =~ ^[A-Za-z]+$ ]] || fail "invalid SMOKE_RECOVERY_MODE '$perm_mode'"
cat >"$home/config/config.toml" <<EOF
[profiles.smoke]
model = "haiku"
mcp = "none"
permission_mode = "$perm_mode"
EOF
if ((recovery)); then
	printf 'extra_args = ["--allowedTools", "Bash(%s)"]\n' "$sleep_cmd" >>"$home/config/config.toml"
fi

# session_field FIELD prints FIELD of the session named $name, or nothing.
session_field() {
	local out
	out=$(timeout -s KILL 10 "$adhoc" list --json 2>/dev/null) || return 0
	if [[ $json_tool == jq ]]; then
		jq -r --arg n "$name" --arg f "$1" \
			'(if type == "array" then . else .sessions // [] end)[] | select(.name == $n) | .[$f] // empty' <<<"$out" |
			head -n 1
	else
		python3 -c '
import json, sys
d = json.loads(sys.argv[3])
for s in (d if isinstance(d, list) else d.get("sessions") or []):
    if s.get("name") == sys.argv[1]:
        print(s.get(sys.argv[2], ""))
        break
' "$name" "$1" "$out"
	fi
}

# wait_for SECONDS DESCRIPTION COMMAND... polls COMMAND every 250ms.
wait_for() {
	local secs=$1 what=$2
	local deadline=$((SECONDS + secs))
	shift 2
	until "$@"; do
		((SECONDS < deadline)) || fail "timed out after ${secs}s waiting for $what"
		sleep 0.25
	done
}

log "socket $socket, ADHOC_HOME $home"
timeout -s KILL 30 "$adhoc" --no-attach || fail "adhoc --no-attach failed"
tm has-session || fail "adhoc --no-attach did not start tmux server $socket"

timeout -s KILL 30 "$adhoc" new --name "$name" --cwd "$cwd" --profile "$name" >/dev/null ||
	fail "adhoc new failed"

id=""
have_id() {
	id=$(session_field id)
	[[ -n $id ]]
}
wait_for 10 "session '$name' in adhoc list" have_id
log "session $id"

have_pane() {
	pane=$(tm list-panes -a -F '#{pane_id}|#{@adhoc_sid}' | awk -F'|' -v sid="$id" '$2 == sid { print $1; exit }')
	[[ -n $pane ]]
}
wait_for 10 "pane with @adhoc_sid=$id" have_pane

# Ready: the daemon reports idle (claude wrote its sessions file, so no
# dialog is blocking) and the screen shows the prompt and has been quiet for
# about a second (typing earlier can lose the Enter).
last_screen=""
quiet_since=$SECONDS
ready() {
	local screen state
	screen=$(tm capture-pane -p -t "$pane") || return 1
	case $screen in
	*"Enter to confirm"* | *"Yes, I trust this folder"* | *"Yes, I accept"*)
		fail "claude shows a dialog (trust or settings). Trust $cwd in claude once by hand, or set SMOKE_CWD to a trusted directory (a git repository is not covered by a trusted parent); this script never answers dialogs." ;;
	esac
	if [[ $screen != "$last_screen" ]]; then
		last_screen=$screen
		quiet_since=$SECONDS
		return 1
	fi
	state=$(session_field state)
	case $state in
	exited) fail "claude exited before becoming ready ($(session_field detail))" ;;
	idle) [[ $screen == *"❯"* ]] && ((SECONDS - quiet_since >= 1)) ;;
	*) return 1 ;;
	esac
}
wait_for 60 "claude ready screen" ready
log "claude ready, sending prompt"

# send_prompt TEXT types TEXT into the session pane, then presses Enter.
send_prompt() {
	tm send-keys -t "$pane" -l "$1"
	sleep 0.5
	tm send-keys -t "$pane" Enter
}

# ---- recovery (--recovery) --------------------------------------------------
if ((recovery)); then
	resume_prefix="시스템 재시작으로" # start of config.DefaultResumePrompt
	rec_prompt="Use the Bash tool to run exactly this command, and when it has finished reply with the single word DONE: $sleep_cmd"
	old_pid=$(claude_proc "$pane") || fail "no claude process in pane $pane"
	log "claude pid $old_pid; asking it to run a 25 s sleep"
	send_prompt "$rec_prompt"

	# The Bash tool is running: PreToolUse set the tool while working.
	sleeping() {
		local state
		state=$(session_field state)
		case $state in
		working) [[ $(session_field tool) == Bash ]] && return 0 ;;
		needs_input) fail "claude asks for permission ($(session_field detail)); --allowedTools did not cover its command" ;;
		done | exited | error) fail "session ended up $state before running the sleep ($(session_field detail))" ;;
		esac
		return 1
	}
	wait_for "$reply_timeout" "the Bash tool to run" sleeping
	sleep 3
	[[ $(session_field state) == working ]] || fail "the turn ended before the simulated reboot ($(session_field state))"

	# Simulated reboot: our tmux server dies with claude and the daemon.
	log "killing tmux server $socket mid-turn (simulated reboot)"
	sock=$(tm display-message -p '#{socket_path}' 2>/dev/null || true)
	tm kill-server 2>/dev/null || true
	server_gone() { ! tm has-session 2>/dev/null; }
	wait_for 10 "tmux server $socket to exit" server_gone
	if [[ -n $sock && $sock == */"$socket" ]]; then
		rm -f "$sock" # tmux 3.4 does not always unlink it
	fi
	claude_gone() { ! kill -0 "$old_pid" 2>/dev/null; }
	wait_for 15 "the old claude (pid $old_pid) to exit" claude_gone
	pane=""

	log "running adhoc --no-attach again"
	timeout -s KILL 30 "$adhoc" --no-attach || fail "adhoc --no-attach (after the reboot) failed"
	wait_for 30 "the restored pane with @adhoc_sid=$id" have_pane
	new_pid=""
	have_proc() { new_pid=$(claude_proc "$pane"); }
	wait_for 15 "the restored claude process" have_proc
	mapfile -t argv < <(tr '\0' '\n' <"/proc/$new_pid/cmdline")
	log "restored claude pid $new_pid: ${argv[*]:0:4} ..."
	resume_ok=0
	for ((i = 0; i + 1 < ${#argv[@]}; i++)); do
		[[ ${argv[i]} == --resume && ${argv[i + 1]} == "$id" ]] && resume_ok=1
	done
	((resume_ok)) || fail "restored claude argv lacks --resume $id: ${argv[*]}"
	[[ ${argv[${#argv[@]} - 1]} == "$resume_prefix"* ]] ||
		fail "restored claude's last argument is not the resume prompt: ${argv[${#argv[@]} - 1]}"
	log "relaunched with --resume $id and the resume prompt"

	saw_working=0
	resumed() {
		local state
		state=$(session_field state)
		case $state in
		working) saw_working=1 ;;
		done) return 0 ;;
		idle) ((saw_working)) && return 0 ;;
		needs_input) fail "the resumed session asks for input ($(session_field detail))" ;;
		exited | error) fail "the resumed session ended up $state ($(session_field detail))" ;;
		esac
		return 1
	}
	wait_for $((reply_timeout + 30)) "the resumed turn (working -> done/idle)" resumed
	log "resumed turn finished: $(clip "$(session_field lastMessage)")"

	events=$(timeout -s KILL 10 "$adhoc" events "$id" --plain --limit 500 2>&1) || fail "adhoc events failed: $events"
	for kind in restore launch; do
		awk -v k="$kind" '$3 == k { found = 1 } END { exit !found }' <<<"$events" ||
			fail "no $kind event recorded; adhoc events:
$events"
	done
	grep -q 'with the resume prompt' <<<"$events" || fail "no 'launch ... with the resume prompt' event:
$events"

	# Read-only: claude's transcript of this session.
	transcript=$(find "$HOME/.claude/projects" -maxdepth 2 -name "$id.jsonl" -print -quit 2>/dev/null || true)
	[[ -n $transcript ]] || fail "no transcript $id.jsonl under ~/.claude/projects"
	grep -qF "$resume_prefix" "$transcript" || fail "the resume prompt is not in $transcript"
	# The assistant's text after the first record carrying the resume prompt.
	after=$(awk -v p="$resume_prefix" 'seen { print } index($0, p) { seen = 1 }' "$transcript")
	if [[ $json_tool == jq ]]; then
		reply=$(jq -Rr 'fromjson? | select(.type == "assistant") | .message.content[]? | select(.type == "text") | .text' <<<"$after")
	else
		reply=$(python3 -c '
import json, sys
for line in sys.stdin:
    try:
        r = json.loads(line)
    except ValueError:
        continue
    if r.get("type") != "assistant":
        continue
    for c in (r.get("message") or {}).get("content") or []:
        if isinstance(c, dict) and c.get("type") == "text":
            print(c.get("text", ""))
' <<<"$after")
	fi
	[[ -n $reply ]] || fail "no assistant reply after the resume prompt in $transcript"
	LC_ALL=C.UTF-8 grep -Eqi 'DONE|interrupt|중단|재시작|완료' <<<"$reply" ||
		fail "the resumed reply mentions neither DONE nor the interruption: $reply"
	log "transcript reply after the resume: $(clip "$reply")"
	log "PASS (recovery)"
	exit 0
fi

# ---- 1. plain reply ---------------------------------------------------------
send_prompt "$prompt"

saw_working=0
replied() {
	local state
	state=$(session_field state)
	case $state in
	working) saw_working=1 ;;
	done) return 0 ;; # done is only reached from working
	idle) ((saw_working)) && return 0 ;;
	needs_input) fail "session asks for input (permission or question); expected a plain reply" ;;
	exited | error) fail "session ended up $state ($(session_field detail))" ;;
	esac
	return 1
}
wait_for "$reply_timeout" "working -> done/idle" replied

# The prompt itself contains "OK", so look for claude's reply marker. The
# marker glyph varies across claude versions, hence only a warning.
screen=$(tm capture-pane -p -t "$pane" || true)
if ! grep -Eq '^[●⏺][[:space:]]+OK' <<<"$screen"; then
	log "warning: no '● OK' reply line on screen (state transitions were fine)"
fi
log "plain reply OK"

# ---- 2. permission prompt ---------------------------------------------------
# Idle (or done) with a quiet screen again before typing, as in ready.
settled() {
	local screen
	screen=$(tm capture-pane -p -t "$pane") || return 1
	if [[ $screen != "$last_screen" ]]; then
		last_screen=$screen
		quiet_since=$SECONDS
		return 1
	fi
	case $(session_field state) in
	idle | done) ((SECONDS - quiet_since >= 1)) ;;
	*) return 1 ;;
	esac
}
last_screen=""
quiet_since=$SECONDS
wait_for 30 "the session to settle" settled
log "asking claude to run 'touch $perm_name' (expects a permission prompt)"
perm_sent=1
send_prompt "$perm_prompt"

saw_working=0
asks_permission() {
	local state
	state=$(session_field state)
	case $state in
	needs_input) return 0 ;;
	working) saw_working=1 ;;
	done | idle)
		if ((saw_working)); then
			[[ -e $perm_file ]] && fail "claude ran the command without a permission prompt (do claude's settings allow touch?)"
			fail "the turn ended without a permission prompt and without creating $perm_name"
		fi
		;;
	exited | error) fail "session ended up $state ($(session_field detail))" ;;
	esac
	return 1
}
wait_for "$reply_timeout" "needs_input (permission prompt)" asks_permission
log "needs_input: $(session_field detail)"

# Approve only claude's permission dialog with "1. Yes" under the cursor:
# Enter picks the highlighted option. (C.UTF-8 so '.' matches a character,
# e.g. the no-break space claude may print after the cursor.)
dialog_ready() {
	local screen
	screen=$(tm capture-pane -p -t "$pane") || return 1
	grep -q 'Do you want' <<<"$screen" &&
		LC_ALL=C.UTF-8 grep -Eq '❯.{1,3}1\. Yes[[:space:]]*$' <<<"$screen"
}
wait_for 15 "claude's permission dialog with '1. Yes' highlighted" dialog_ready
tm send-keys -t "$pane" Enter
log "approved with Enter"

approved() {
	local state
	state=$(session_field state)
	case $state in
	done | idle) return 0 ;;
	exited | error) fail "session ended up $state ($(session_field detail))" ;;
	esac
	return 1
}
wait_for "$reply_timeout" "done/idle after the approval" approved
[[ -e $perm_file ]] || fail "$perm_name was not created after the approval"
rm -f "$perm_file"
log "permission prompt OK ($perm_name created and deleted)"

# ---- 3. hooks ---------------------------------------------------------------
# The states above could come from claude's sessions file alone; these
# events only come from the adhoc plugin's hooks run by claude.
events=$(timeout -s KILL 10 "$adhoc" events "$id" --plain --limit 500 2>&1) || fail "adhoc events failed: $events"
for kind in SessionStart UserPromptSubmit PreToolUse PermissionRequest PostToolUse Stop; do
	awk -v k="$kind" '$3 == k { found = 1 } END { exit !found }' <<<"$events" ||
		fail "no $kind hook event recorded; adhoc events:
$events"
done
log "hook events OK"
log "PASS"
