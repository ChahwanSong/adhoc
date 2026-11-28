#!/bin/bash
# usage: log-hook.sh <EventName>   (reads hook JSON on stdin, appends one JSON line)
ev="${1:-unknown}"
S=/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin
out="${ADHOC_SPIKE_LOG:-$S/events.jsonl}"
t0=$(date +%s.%N)
input=$(cat)
# optional artificial delay for overhead tests: create $S/sleep.<Event> containing seconds
if [ -f "$S/sleep.$ev" ]; then sleep "$(cat "$S/sleep.$ev")"; fi
if [ -f "$S/sleep.ALL" ]; then sleep "$(cat "$S/sleep.ALL")"; fi
names=$(compgen -e | grep -E '^(CLAUDE|ANTHROPIC|OTEL)' | sort | jq -R . | jq -sc .)
gpid=$(ps -o ppid= -p "$PPID" 2>/dev/null | tr -d ' ')
pcomm=$(ps -o comm= -p "$PPID" 2>/dev/null)
gcomm=$(ps -o comm= -p "$gpid" 2>/dev/null)
line=$(jq -c -n \
  --arg ev "$ev" --arg ts "$t0" --arg te "$(date +%s.%N)" --arg raw "$input" \
  --argjson names "$names" \
  --arg pid "$$" --arg ppid "$PPID" --arg pcomm "$pcomm" --arg gpid "$gpid" --arg gcomm "$gcomm" \
  --arg tty "$( [ -t 0 ] && echo yes || echo no )" \
  '{event:$ev, ts:($ts|tonumber), te:($te|tonumber),
    stdin:(try ($raw|fromjson) catch $raw),
    proc:{pid:$pid, ppid:$ppid, pcomm:$pcomm, gpid:$gpid, gcomm:$gcomm, stdin_tty:$tty},
    env:{CLAUDE_PROJECT_DIR:env.CLAUDE_PROJECT_DIR, CLAUDE_PLUGIN_ROOT:env.CLAUDE_PLUGIN_ROOT,
         CLAUDE_PLUGIN_DATA:env.CLAUDE_PLUGIN_DATA, CLAUDE_SESSION_ID:env.CLAUDE_SESSION_ID,
         CLAUDE_CODE_SESSION_ID:env.CLAUDE_CODE_SESSION_ID, CLAUDE_EFFORT:env.CLAUDE_EFFORT,
         CLAUDE_CODE_ENTRYPOINT:env.CLAUDE_CODE_ENTRYPOINT, CLAUDECODE:env.CLAUDECODE,
         CLAUDE_PID:env.CLAUDE_PID, ADHOC_SID:env.ADHOC_SID,
         TMUX_PANE:env.TMUX_PANE, TMUX:env.TMUX, PWD:env.PWD,
         claude_like_names:$names}}')
( flock 9; printf '%s\n' "$line" >&9 ) 9>>"$out"
exit 0
