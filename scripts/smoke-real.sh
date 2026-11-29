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
# With --orchestrate it runs the orchestration scenario instead (plan v0.5
# Task 5). The session uses a profile named "orchestrator" (orchestrate =
# true, model SMOKE_MODEL) in a fresh directory SMOKE_CWD/orch.XXXXXX that
# the script creates with two short text files a.txt and b.txt and deletes
# afterwards (SMOKE_CWD must be given and trusted; the new directory is not a
# git repository, so it inherits that trust). It checks that the session's
# orchestrate flag is on, sends the prompt "a.txt와 b.txt를 각각 요약하고 두
# 요약을 비교해줘." and requires at least SMOKE_ORCH_MIN_AGENTS (default 2)
# SubagentStart events whose agent_type starts with "adhoc:" in `adhoc
# events` within SMOKE_ORCH_TIMEOUT seconds (default 240), then the turn to
# end: done/idle with no subagent running for 5 s, within SMOKE_ORCH_DONE
# seconds of the prompt (default 480). A permission prompt fails the run:
# the session runs in permission mode SMOKE_ORCH_MODE (default "default")
# with read-only tools pre-approved (--allowedTools). Finally it prints the
# evidence read (read-only) from claude's transcript: how often the protocol
# was injected, every Agent call with its subagent_type, the most Agent
# calls in one assistant message (parallel launch), whether a reviewer or
# tester was used, and excerpts of the orchestrator's first and last reply.
# SMOKE_ORCH_DIR runs the scenario in an existing directory instead (kept,
# no files created) and SMOKE_ORCH_PROMPT replaces the prompt, e.g. for a
# code task with SMOKE_ORCH_MODE=bypassPermissions.
#
# With --flow it runs the flow engine scenario instead (plan v0.8 Task 5):
# no session; it creates a temp git repository SMOKE_FLOW_REPO (default
# $HOME/workspace/.adhoc-smoke/flowrepo, which must not exist) holding a
# tiny shell project (README.md, add.sh), runs `adhoc flow new` there with
# SMOKE_FLOW_GOAL (default "README에 사용법 섹션을 추가하고, add.sh에 두 수를
# 더하는 함수와 테스트를 작성해") and --model SMOKE_MODEL, and follows `adhoc
# flow show --json` until the flow stops (SMOKE_FLOW_TIMEOUT seconds,
# default 900). Real `claude -p` workers run with the default role
# permission profiles (the -p mode skips the trust dialog). It requires the
# flow to end done with >= 2 tasks, at least one write task, every write
# task done with a passing review, a merge commit on adhoc/flow-<id> and
# main unchanged, and checks the goal on the flow branch: a usage section
# in README.md, an add function in add.sh and a changed test file. It
# prints the flow, each task's outcome (role, kind, state, try, review,
# result), the summary, the branch history and the new files. A flow that
# waits for approval fails the run (its denials are printed) unless
# SMOKE_FLOW_APPROVE=1, which approves the denied calls and continues;
# SMOKE_FLOW_RUN_TESTS=1 also runs the changed test files with bash in the
# flow worktree (model-written code: off by default). The repository (with
# the flow's worktrees) is deleted afterwards, and a still running flow is
# cancelled first.
#
# Usage: scripts/smoke-real.sh [--recovery | --orchestrate | --flow]
# Environment:
#   ADHOC_BIN          adhoc binary (default: <repo>/bin/adhoc; run `make build`)
#   SMOKE_CWD          session directory (default: the repository root; see above)
#   SMOKE_TIMEOUT      seconds to wait for each reply (default: 120)
#   SMOKE_KEEP=1       keep the temp ADHOC_HOME (logs, db) after the run
#   SMOKE_RECOVERY_MODE  permission mode of the --recovery session
#                      (default: bypassPermissions; see above)
#   SMOKE_MODEL        model of the session: haiku (default) or sonnet
#   SMOKE_ORCH_MODE, SMOKE_ORCH_TIMEOUT, SMOKE_ORCH_DONE, SMOKE_ORCH_MIN_AGENTS,
#   SMOKE_ORCH_DIR, SMOKE_ORCH_PROMPT  --orchestrate settings (see above)
#   SMOKE_FLOW_REPO, SMOKE_FLOW_GOAL, SMOKE_FLOW_TIMEOUT, SMOKE_FLOW_APPROVE,
#   SMOKE_FLOW_RUN_TESTS  --flow settings (see above)
set -euo pipefail

usage='usage: scripts/smoke-real.sh [--recovery | --orchestrate | --flow]'
recovery=0
orchestrate=0
flow=0
for arg in "$@"; do
	case $arg in
	--recovery) recovery=1 ;;
	--orchestrate) orchestrate=1 ;;
	--flow) flow=1 ;;
	*)
		printf 'smoke: unknown argument %s (%s)\n' "$arg" "$usage" >&2
		exit 2
		;;
	esac
done
if ((recovery + orchestrate + flow > 1)); then
	printf 'smoke: --recovery, --orchestrate and --flow are separate scenarios (%s)\n' "$usage" >&2
	exit 2
fi

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
adhoc=${ADHOC_BIN:-"$root/bin/adhoc"}
cwd=${SMOKE_CWD:-"$root"}
reply_timeout=${SMOKE_TIMEOUT:-120}
name=smoke
prompt="Reply with the single word OK"
perm_name=smoke-perm.txt
sleep_cmd="python3 -c 'import time; time.sleep(25)'" # --recovery
perm_prompt="Use the Bash tool to run exactly this command in the current directory, then reply DONE: touch $perm_name"
model=${SMOKE_MODEL:-haiku}
orch_prompt=${SMOKE_ORCH_PROMPT:-"a.txt와 b.txt를 각각 요약하고 두 요약을 비교해줘."}
orch_timeout=${SMOKE_ORCH_TIMEOUT:-240}
orch_done=${SMOKE_ORCH_DONE:-480}
orch_min=${SMOKE_ORCH_MIN_AGENTS:-2}
orch_dir=""    # the directory --orchestrate created (deleted on exit)
orch_parent="" # ... and where
flow_repo=${SMOKE_FLOW_REPO:-"$HOME/workspace/.adhoc-smoke/flowrepo"}
flow_goal=${SMOKE_FLOW_GOAL:-"README에 사용법 섹션을 추가하고, add.sh에 두 수를 더하는 함수와 테스트를 작성해"}
flow_timeout=${SMOKE_FLOW_TIMEOUT:-900}
flow_id=""          # the flow --flow started
flow_made_repo=0    # --flow created $flow_repo, so it is ours to delete
flow_made_parent=0  # ... and its parent directory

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
case $model in
haiku | sonnet) ;;
*) fail "SMOKE_MODEL must be haiku or sonnet, not '$model'" ;;
esac
for n in "$orch_timeout" "$orch_done" "$orch_min"; do
	[[ $n =~ ^[0-9]+$ ]] || fail "SMOKE_ORCH_TIMEOUT, SMOKE_ORCH_DONE and SMOKE_ORCH_MIN_AGENTS must be numbers"
done
if ((orchestrate)) && [[ -z ${SMOKE_CWD:-} && -z ${SMOKE_ORCH_DIR:-} ]]; then
	fail "--orchestrate needs SMOKE_CWD (a trusted directory to create its temp directory in) or SMOKE_ORCH_DIR"
fi
if ((orchestrate)) && [[ -n ${SMOKE_ORCH_DIR:-} ]]; then
	cwd=$SMOKE_ORCH_DIR
fi
[[ -d $cwd ]] || fail "session directory $cwd does not exist"
cwd=$(cd "$cwd" && pwd)
perm_file="$cwd/$perm_name"
((recovery || orchestrate || flow)) || [[ ! -e $perm_file ]] || fail "$perm_file already exists; remove it first (the permission scenario creates and deletes it)"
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

# flow_procs prints the pids of live processes running with
# $ADHOC_FLOW=$flow_id (the flow's runner and claude workers).
flow_procs() {
	local d
	[[ -n $flow_id ]] || return 0
	for d in /proc/[0-9]*; do
		[[ -O $d ]] || continue # only our own processes
		{ tr '\0' '\n' <"$d/environ"; } 2>/dev/null | grep -qx "ADHOC_FLOW=$flow_id" && printf '%s\n' "${d#/proc/}"
	done
	return 0
}

cleanup() {
	local rc=$? sock="" pids="" p pid
	# A flow still running is cancelled first: its runner stops the workers.
	if [[ -n $flow_id ]] && [[ -n $(flow_procs) ]]; then
		timeout -s KILL 30 "$adhoc" flow cancel "$flow_id" >/dev/null 2>&1 || true
	fi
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
	# Flow workers we started that outlived their runner: their groups.
	for _ in $(seq 40); do
		[[ -n $(flow_procs) ]] || break
		sleep 0.25
	done
	for pid in $(flow_procs); do
		kill -TERM -- "-$(ps -o pgid= -p "$pid" | tr -d ' ')" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
	done
	# Created by --flow (it did not exist before), so it is ours.
	if ((flow_made_repo)); then
		rm -rf "$flow_repo"
		if ((flow_made_parent)); then
			rmdir "$(dirname "$flow_repo")" 2>/dev/null || true
		fi
	fi
	# It did not exist before the run (checked above).
	if ((perm_sent)); then
		rm -f "$perm_file"
	fi
	# Created by --orchestrate (mktemp), so it is ours.
	if [[ -n $orch_dir && $orch_dir == "$orch_parent"/orch.* ]]; then
		rm -rf "$orch_dir"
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
profile=$name
if ((recovery)); then
	perm_mode=${SMOKE_RECOVERY_MODE:-bypassPermissions}
elif ((orchestrate)); then
	perm_mode=${SMOKE_ORCH_MODE:-default}
	profile=orchestrator
fi
[[ $perm_mode =~ ^[A-Za-z]+$ ]] || fail "invalid permission mode '$perm_mode'"
cat >"$home/config/config.toml" <<EOF
[profiles.$profile]
model = "$model"
mcp = "none"
permission_mode = "$perm_mode"
EOF
if ((recovery)); then
	printf 'extra_args = ["--allowedTools", "Bash(%s)"]\n' "$sleep_cmd" >>"$home/config/config.toml"
elif ((orchestrate)); then
	# Agents read the files; pre-approve read-only tools so no permission
	# prompt blocks the run in the default mode.
	cat >>"$home/config/config.toml" <<'EOF'
orchestrate = true
extra_args = ["--allowedTools", "Read", "Glob", "Grep", "Bash(cat:*)", "Bash(head:*)", "Bash(wc:*)", "Bash(ls:*)", "Bash(diff:*)"]
EOF
	if [[ -z ${SMOKE_ORCH_DIR:-} ]]; then
		orch_parent=$cwd
		orch_dir=$(mktemp -d "$orch_parent/orch.XXXXXX")
		cat >"$orch_dir/a.txt" <<'EOF'
The Lighthouse Keeper
Mara kept the lighthouse on Gull Rock for thirty years. Every night she climbed
the 142 steps, trimmed the wick and watched the beam sweep the dark water. When
the coast guard installed an automatic lamp, she stayed on anyway, logging the
weather and the passing ships, because she believed a light needs someone who
cares whether it shines.
EOF
		cat >"$orch_dir/b.txt" <<'EOF'
Automated Lighthouses: A Short Report
Since the 1990s most lighthouses have been automated. Solar-powered LED lamps,
remote monitoring and backup batteries cut operating costs by about 80 percent
and removed the need for resident keepers. Critics note that automation ended a
centuries-old profession and that unmanned stations are slower to report
wrecks, while supporters point to fewer outages and lower maintenance.
EOF
		cwd=$orch_dir
	fi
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

# ---- flow (--flow) ----------------------------------------------------------
if ((flow)); then
	command -v git >/dev/null || fail "--flow needs git"
	[[ $json_tool == jq ]] || fail "--flow needs jq"
	for n in "$flow_timeout"; do
		[[ $n =~ ^[0-9]+$ ]] || fail "SMOKE_FLOW_TIMEOUT must be a number"
	done
	[[ ! -e $flow_repo ]] || fail "$flow_repo already exists; remove it first (--flow creates and deletes it)"
	flow_parent_dir=$(dirname "$flow_repo")
	if [[ ! -d $flow_parent_dir ]]; then
		mkdir -p "$flow_parent_dir"
		flow_made_parent=1
	fi
	mkdir "$flow_repo"
	flow_made_repo=1
	# g ARGS... runs git in the temp repository with a timeout. It has its
	# own identity (the flow commits and merges there), never the user's.
	g() { timeout -s KILL 30 git -C "$flow_repo" "$@"; }
	g init -q -b main
	g config user.name "adhoc smoke"
	g config user.email "smoke@adhoc.invalid"
	g config commit.gpgsign false
	cat >"$flow_repo/README.md" <<'EOF'
# calc

A tiny collection of shell arithmetic helpers.
EOF
	cat >"$flow_repo/add.sh" <<'EOF'
#!/usr/bin/env bash
# add.sh: arithmetic helpers for calc.
EOF
	chmod +x "$flow_repo/add.sh"
	g add README.md add.sh
	g commit -q -m "initial calc project"
	flow_base=$(g rev-parse HEAD)
	log "temp repository $flow_repo (base $flow_base)"

	log "goal: $flow_goal (model $model)"
	t0=$SECONDS
	out=$(timeout -s KILL 30 "$adhoc" flow new "$flow_goal" --cwd "$flow_repo" --model "$model" 2>&1) ||
		fail "adhoc flow new failed: $out"
	flow_id=$(sed -n 's/^flow \([0-9a-f]\{8\}\) created$/\1/p' <<<"$out" | head -n 1)
	[[ -n $flow_id ]] || fail "no flow id in: $out"
	log "flow $flow_id started"

	flow_json() { timeout -s KILL 10 "$adhoc" flow show "$flow_id" --json 2>/dev/null; }
	last_line=""
	approvals=0
	finished() {
		local js line state
		js=$(flow_json) || return 1
		state=$(jq -r '.state' <<<"$js")
		line=$(jq -r '"\(.state) \(.done)/\(.total)" + ([.tasks[] | " \(.id)=\(.state)" + (if .attempt > 1 then "×\(.attempt)" else "" end)] | join(""))' <<<"$js")
		if [[ $line != "$last_line" ]]; then
			log "[$((SECONDS - t0))s] $line"
			last_line=$line
		fi
		case $state in
		done | failed | cancelled)
			[[ $(jq -r '.running' <<<"$js") != true ]]
			return
			;;
		needs_approval)
			[[ $(jq -r '.running' <<<"$js") != true ]] || return 1
			if [[ ${SMOKE_FLOW_APPROVE:-0} != 1 ]]; then
				jq -r '.tasks[] | select(.state == "needs_approval") | "smoke:   denied in \(.id): \([.denials[]? | "\(.tool) \(.input)"] | join("; "))"' <<<"$js"
				return 0
			fi
			local task
			for task in $(jq -r '.tasks[] | select(.state == "needs_approval") | .id' <<<"$js"); do
				log "approving $task (SMOKE_FLOW_APPROVE=1): $(timeout -s KILL 30 "$adhoc" flow approve "$flow_id" "$task" 2>&1 | head -n 1)"
				approvals=$((approvals + 1))
			done
			return 1
			;;
		esac
		return 1
	}
	wait_for "$flow_timeout" "flow $flow_id to finish" finished
	elapsed=$((SECONDS - t0))
	js=$(flow_json) || fail "adhoc flow show --json failed"

	log "---- adhoc flow show $flow_id ----"
	timeout -s KILL 10 "$adhoc" flow show "$flow_id" | sed 's/^/smoke:   /'
	log "---- per-task outcomes ----"
	jq -r '.tasks[] | "smoke:   \(.id) [\(.role), \(.kind)] \(.state), try \(.attempt)" +
		(if .review then ", review \(.review.verdict)" + (if (.review.issues | length) > 0 then " (\(.review.issues | join("; ")))" else "" end) else "" end)' <<<"$js"
	jq -r '.tasks[] | "\(.id)\t\(.result // "" | gsub("[[:cntrl:]]+"; " "))"' <<<"$js" |
		while IFS=$'\t' read -r tid text; do
			printf 'smoke:     %s: %s\n' "$tid" "$(clip "$text")"
		done
	log "---- summary ----"
	jq -r '.summary // ""' <<<"$js" | tr -d '\000-\010\013-\037\177' | sed 's/^/smoke:   /'

	state=$(jq -r '.state' <<<"$js")
	total=$(jq -r '.total' <<<"$js")
	writes=$(jq '[.tasks[] | select(.kind == "write")] | length' <<<"$js")
	unreviewed=$(jq -r '[.tasks[] | select(.kind == "write" and (.state != "done" or .review.verdict != "pass")) | .id] | join(", ")' <<<"$js")
	branch=$(jq -r '.branch // ""' <<<"$js")
	[[ $state == done ]] || fail "flow ended $state after ${elapsed}s: $(jq -r '.error // ""' <<<"$js")"
	((total >= 2)) || fail "the planner made $total task(s), want >= 2"
	((writes >= 1)) || fail "the plan has no write task"
	[[ -z $unreviewed ]] || fail "write tasks without a passing review: $unreviewed"
	[[ $branch == "adhoc/flow-$flow_id" ]] || fail "unexpected flow branch '$branch'"
	merges=$(g rev-list --merges --count "$flow_base..$branch")
	((merges >= 1)) || fail "no merge commit on $branch (integrate did not merge)"
	[[ $(g rev-parse main) == "$flow_base" ]] || fail "main moved: the flow must leave the base branch alone"
	log "---- $branch: $merges merge(s) over $flow_base ----"
	g log --format='%h %s' "$flow_base..$branch" | sed 's/^/smoke:   /'
	g diff --stat "$flow_base" "$branch" | sed 's/^/smoke:   /'

	# The goal, checked on the flow branch (the reviewer already passed it).
	readme=$(g show "$branch:README.md")
	LC_ALL=C.UTF-8 grep -Eqi '사용법|usage' <<<"$readme" || fail "README.md on $branch has no usage section"
	addsh=$(g show "$branch:add.sh")
	grep -Eq '(^|[[:space:]])(function[[:space:]]+add[[:alnum:]_]*|add[[:alnum:]_]*[[:space:]]*\(\))' <<<"$addsh" ||
		fail "add.sh on $branch defines no add function"
	tests=$(g diff --name-only "$flow_base" "$branch" | grep -Ei 'test' || true)
	# The goal ("add.sh에 … 함수와 테스트를 작성해") can also be read as tests
	# inside add.sh itself, so accept test code there when no test file changed.
	if [[ -z $tests ]]; then
		grep -Eq '(^|[[:space:]])(function[[:space:]]+test[[:alnum:]_]*|test[[:alnum:]_]*[[:space:]]*\(\))|assert|expect' <<<"$addsh" ||
			fail "no test file changed on $branch and add.sh holds no test code"
		log "tests live inside add.sh (no separate test file)"
	fi
	log "---- add.sh ----"
	head -n 40 <<<"$addsh" | sed 's/^/smoke:   | /'
	for tf in $tests; do
		log "---- $tf ----"
		g show "$branch:$tf" | head -n 60 | sed 's/^/smoke:   | /'
	done
	if [[ ${SMOKE_FLOW_RUN_TESTS:-0} == 1 ]]; then
		wt=$(jq -r '.worktree // ""' <<<"$js")
		for tf in $tests; do
			if (cd "$wt" && timeout -s KILL 20 bash "$tf" </dev/null >/dev/null 2>&1); then
				log "test $tf: exit 0"
			else
				fail "test $tf failed in $wt"
			fi
		done
	fi
	log "flow done in ${elapsed}s: $total tasks ($writes write), $merges merge(s), approvals $approvals"
	log "PASS (flow)"
	exit 0
fi

timeout -s KILL 30 "$adhoc" new --name "$name" --cwd "$cwd" --profile "$profile" >/dev/null ||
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

# ---- orchestration (--orchestrate) ------------------------------------------
if ((orchestrate)); then
	on=$(session_field orchestrate)
	[[ $on == true || $on == True ]] || fail "the orchestrator profile did not turn orchestration on (orchestrate='$on')"
	log "orchestration on (model $model, permission mode $perm_mode, cwd $cwd)"
	log "prompt: $orch_prompt"
	t0=$SECONDS
	send_prompt "$orch_prompt"

	# orch_evidence prints what claude's transcript (read-only) shows, via
	# scripts/orch-evidence.py.
	orch_evidence() {
		local transcript
		transcript=$(find "$HOME/.claude/projects" -maxdepth 2 -name "$id.jsonl" -print -quit 2>/dev/null || true)
		if [[ -z $transcript ]] || ! command -v python3 >/dev/null; then
			log "warning: no transcript $id.jsonl under ~/.claude/projects or no python3; no transcript evidence"
			return 0
		fi
		python3 -I "$root/scripts/orch-evidence.py" "$transcript" || log "warning: orch-evidence.py failed"
	}

	# Enough adhoc:* agents started in time, then the turn is over: done or
	# idle with no subagent running, for 5 s (automatic turns that report
	# the agents' results can follow a short gap). A turn that ends with too
	# few agents fails after those 5 s instead of waiting for the timeout.
	events=""
	agents=0
	saw_working=0
	quiet=-1
	first_agents=-1
	orchestrated() {
		local state sub over=0
		state=$(session_field state)
		case $state in
		working) saw_working=1 ;;
		needs_input)
			orch_evidence
			fail "the session asks for input ($(session_field detail)); the orchestration run must not need a prompt (see SMOKE_ORCH_MODE)"
			;;
		exited | error) fail "session ended up $state ($(session_field detail))" ;;
		esac
		events=$(timeout -s KILL 10 "$adhoc" events "$id" --plain --limit 500 2>/dev/null) || events=""
		agents=$(awk '$3 == "SubagentStart" && $4 ~ /^adhoc:/ { n++ } END { print n + 0 }' <<<"$events")
		sub=$(session_field subagents)
		if [[ $state == done || $state == idle ]] && ((saw_working)) && [[ ${sub:-0} == 0 ]]; then
			((quiet >= 0)) || quiet=$SECONDS
			((SECONDS - quiet < 5)) || over=1
		else
			quiet=-1
		fi
		if ((agents < orch_min)); then
			if ((over || SECONDS - t0 >= orch_timeout)); then
				orch_evidence
				((over)) &&
					fail "the turn ended after $((SECONDS - t0))s with $agents SubagentStart event(s) of an adhoc:* agent (want >= $orch_min)"
				fail "only $agents SubagentStart event(s) of an adhoc:* agent within ${orch_timeout}s (want >= $orch_min)"
			fi
			return 1
		fi
		if ((first_agents < 0)); then
			first_agents=$((SECONDS - t0))
			log "$agents adhoc:* agents started within ${first_agents}s"
		fi
		((over))
	}
	wait_for "$orch_done" ">= $orch_min adhoc:* agents and the end of the turn" orchestrated
	log "turn over after $((SECONDS - t0))s: $(clip "$(session_field lastMessage)")"
	log "agents started (adhoc events):"
	awk '$3 == "SubagentStart" { n[$4]++ } END { for (t in n) printf "smoke:   %s x%d\n", t, n[t] }' <<<"$events" | sort
	log "SubagentStop events: $(awk '$3 == "SubagentStop" && $4 ~ /^adhoc:/ { n++ } END { print n + 0 }' <<<"$events")"

	orch_evidence
	log "PASS (orchestrate)"
	exit 0
fi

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
