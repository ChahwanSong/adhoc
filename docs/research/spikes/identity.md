# Spike: identity

(Recorded 2026-11-28 on native Ubuntu 24.04, tmux 3.4, Claude Code 2.1.332.)

```text
SUMMARY:
Track spike-identity was run on native Ubuntu 24.04 with tmux 3.4 and Claude Code 2.1.332, every run using --model haiku, on private sockets spike-identity and spike-identity-outer. Everything planned for session identity and recovery works.
- `claude --session-id <uuid> -n <name>` sets the id and the name.
- `claude --resume <uuid>` reopens the same transcript `~/.claude/projects/<slug>/<uuid>.jsonl` and appends to it (no new file). The session id stays the same and the answer was PINEAPPLE.
- A positional prompt given with `--resume` is submitted automatically, and the session stays interactive.
- `/exit` + Enter exits cleanly with status 0 and prints a resume hint.
- Crash recovery works after both SIGHUP (tmux kill-server) and SIGKILL. After SIGHUP, claude records the killed Bash call as exit 137. After SIGKILL, the transcript ends on a tool_use with no result; every line is still valid JSON, there are no NUL bytes, and the file ends with a newline. On resume claude adds a synthetic error tool_result ("[Tool call interrupted: ... outcome is unknown ...]"), and the model correctly reported the interrupted state.

Things the design must handle:
- **Collision check is per directory.** "Error: Session ID X is already in use." (exit 1) only checks the current directory's project folder.
- **No transcript until the first prompt.** A session with no prompt yet can't be resumed.
- **Trust is stored and inherited.** It lives at `~/.claude.json` `.projects[<abs path>].hasTrustDialogAccepted` and covers subfolders. The trust dialog's default choice is "No, exit".
  - Correction (v0.1 review, claude 2.1.332): inheritance stops at the git root. Claude walks from the cwd up to the nearest directory with a `.git` dir or file (worktrees count) and no further; only outside a git repository does a trusted ancestor anywhere above cover the cwd. The proj2/sub result above came from a non-git directory.
- **pane_title shows no busy/idle state.** It is "✳ <name>" all the time.
- **Better status fallback.** `~/.claude/sessions/<pid>.json` has `status` = idle | busy | waiting, plus `waitingFor` and `tmux` fields.
- **CLAUDE_* env vars leak in.** If the tmux server is started from inside a Claude Code session, child claudes pick up that session's identity, so adhoc must clean the environment.

RECIPES:
## Clean-env private tmux server (stops parent Claude env vars leaking into children)
cat > tm <<'EOF'
#!/bin/sh
exec env -i HOME="$HOME" USER="$USER" LOGNAME="$USER" SHELL=/bin/zsh PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin" LANG=en_US.UTF-8 TERM=xterm-256color XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR" tmux -L spike-identity "$@"
EOF
./tm -f /dev/null new-session -d -s id -x 200 -y 50 -c $DIR
./tm set -g remain-on-exit on
./tm show-environment -g | grep -c CLAUDE   # expect 0
## Launch with assigned identity + name, accept trust, send prompt
U=$(uuidgen)
./tm new-window -d -t id:1 -n c1 -c $DIR "claude --model haiku --session-id $U -n spike-identity"
# trust dialog default is 'No, exit' -> move down then confirm
./tm send-keys -t id:1 Down; sleep 0.4; ./tm send-keys -t id:1 Enter
./tm send-keys -t id:1 -l 'Remember the word PINEAPPLE. Reply only OK.'; ./tm send-keys -t id:1 Enter
ls ~/.claude/projects/*/$U.jsonl
## Clean exit
./tm send-keys -t id:1 -l '/exit'; sleep 0.6; ./tm send-keys -t id:1 Enter
# poll: ./tm display -p -t id:1 '#{pane_dead} #{pane_dead_status}'  -> '1 0'
## Resume, and resume with an auto-submitted prompt
./tm new-window -d -t id:2 -c $DIR "claude --model haiku --resume $U"
./tm new-window -d -t id:3 -c $DIR "claude --model haiku --resume $U 'What was the word? one word'"   # prompt auto-submitted, stays interactive
## Crash simulation (true SIGKILL of the whole process tree) then recovery
# killtree.sh (bash): desc(){ for c in $(pgrep -P "$1"); do echo $c; desc $c; done; }; pids=("$1" $(desc "$1")); kill -9 "${pids[@]}"
./killtree.sh $(./tm display -p -t id:1 '#{pane_pid}'); ./tm kill-server
python3 -I tailkeys.py ~/.claude/projects/<slug>/$U.jsonl 10   # last line = assistant tool_use, no tool_result
./tm -f /dev/null new-session -d -s id -c $DIR
./tm new-window -d -t id:1 -c $DIR "claude --model haiku --resume $U 'Your process was killed by a crash. Check what you were doing and report the state in one sentence.'"
## Recovery decision rule (no slug computation needed)
if ls ~/.claude/projects/*/"$U".jsonl >/dev/null 2>&1; then CMD="claude --resume $U"; else CMD="claude --session-id $U -n $NAME"; fi   # run in the session's ORIGINAL cwd
## Untrusted-folder pre-check (read-only)
jq -r --arg p "$ABS" '.projects as $P | [$p | until(. == "" ; sub("/[^/]*$"; ""))] | .' ~/.claude.json  # (illustrative)
# Go: for d := abs; ; d = filepath.Dir(d) { if cfg.Projects[d].HasTrustDialogAccepted { trusted } ; if d == "/" {break} }
## Status fallback with PID-reuse check
f=~/.claude/sessions/$PID.json; jq -c '{sessionId,status,waitingFor,tmux,procStart}' $f; awk '{print $22}' /proc/$PID/stat   # must equal procStart
## Slug computation (only if needed)
python3 -c "import re,sys;p=sys.argv[1];s=re.sub(r'[^a-zA-Z0-9]','-',p)  # per UTF-16 unit; emoji -> '--'
print(s if len(s)<=200 else s[:200]+'-'+b36(abs(int32(java_hashCode_utf16(p)))))" /abs/path

GOTCHAS:
- CLAUDE_* env vars leak in: a tmux server inherits the starting client's whole environment. If adhoc (or its tmux server) is started from inside a Claude Code session, CLAUDECODE / CLAUDE_CODE_SESSION_ID / CLAUDE_CODE_CHILD_SESSION / CLAUDE_CODE_MESSAGING_SOCKET+TOKEN / CLAUDE_PID reach every child claude. The child then adopts the parent's name (nameSource 'peer') and writes a custom-title into its transcript at launch. Start the server with a filtered env or wrap each command in `env -u ...`.
- The trust dialog's default selection is 'No, exit'. Blindly sending Enter makes claude exit with STATUS 0 ('Claude Code didn't start because this folder isn't trusted.'), so the exit code can't distinguish this from a normal exit. Digit keys don't work here; send Down, then Enter.
- The --session-id collision check covers only the current cwd's project folder. The same UUID launched from another cwd creates a second <uuid>.jsonl under another slug, and resume could then be ambiguous. Always generate fresh UUIDs and always resume in the original cwd.
- No transcript exists until the first prompt (even with -n). Recovering a session that never received a prompt must use --session-id again, not --resume ('No conversation found with session ID').
- pane_title is NOT a busy indicator in 2.1.332. It stays '✳ <name>' (or the auto topic title) through busy, waiting and idle; no OSC is emitted during a turn.
- ~/.claude/sessions/<pid>.json is written only after the trust dialog. It disappeared within about 1 s after SIGKILL here (probably cleaned up by another live claude), but it could just as well be left stale. Always check the pid is alive and that procStart matches /proc/<pid>/stat field 22.
- A sessions-json 'tmux' value like 'id:@9.%9' (session:@window_id.%pane_id) does not include the socket name. Keep your own mapping, don't parse it.
- Typing '/exit' opens the autocomplete; wait about 0.5 s before Enter (Enter then picks the highlighted '/exit').
- Ghost prompt-suggestion text and placeholder 'Try "..."' text appear inside the input box. A screen-pattern status detector must not treat a non-empty '❯ ...' line as typed input.
- pane_current_command stays 'claude' after the process dies; use #{pane_dead}/#{pane_dead_status}/#{pane_dead_signal} with remain-on-exit on. pane_dead_status can be empty for very fast exits.
- Whether a permission prompt appears depends on a command checker, not just the mode: 'echo $((6*7)); sleep 4' ran with no prompt, while 'for i in ...; do echo $i' asked ('A variable in this command can't be checked before it runs').
- When settings.json sets defaultMode, a --permission-mode passed at launch is not restored by a later --resume without the flag; pass it again on every resume.
- -p mode prints a sign-in expiry warning line before the answer (streams were merged, so which one is unknown). Don't parse the first line of -p output as the answer.
- A one-time 'Make auto mode your default permission mode?' modal can appear right after trust (sessions json would show waitingFor 'dialog open'). A fresh corporate install may also show theme/onboarding/API-key screens (not observable here: hasCompletedOnboarding=true).
- This machine's transcripts are large (about 450 KB after one tiny turn: prompt_snapshot, api-request-blob, skill_listing). Stream-parse and tail, never load whole files into memory for 20 sessions.
- Shell gotcha seen during the spike: in zsh, `kill -9 $T` with a space-separated string fails ('illegal pid'). Use arrays (bash) or exec.Command with separate args in Go.

RECS:
- Session identity: adhoc generates a UUIDv4 per session and stores {uuid, name, cwd, launch flags, permission mode} in its own state file. Launch with `claude --session-id <uuid> -n <name> [--plugin-dir ...]` in the session's cwd.
- Recovery after reboot or crash: for each stored session, if a file matching ~/.claude/projects/*/<uuid>.jsonl exists, use `claude --resume <uuid> [flags again] '<continue prompt>'` in the ORIGINAL cwd. Otherwise use `claude --session-id <uuid> -n <name>`. Find the file by glob rather than computing the slug; Go implementation of the slug rule if needed: per-UTF-16-unit [^A-Za-z0-9] -> '-', and if longer than 200 then s[:200]+'-'+base36(abs(int32(javaHashCode(path)))).
- Crash badge: a session is 'interrupted' if the last user/assistant record in the transcript is an assistant tool_use with no matching tool_result, or if ~/.claude.json projects[cwd].lastGracefulShutdown==false while adhoc didn't stop it. Claude adds the synthetic interrupted tool_result itself on resume, so a short continue prompt (as tested) is enough.
- Use the tested continue prompt as the default reboot-resume prompt (make it configurable): 'Your process was killed by a crash. Check what you were doing and report the state in one sentence.' Haiku answered correctly and checked process state itself.
- Status: hooks first; then ~/.claude/sessions/<pid>.json (status idle/busy/waiting + waitingFor 'permission prompt'/'dialog open'), checking pid==pane_pid, sessionId==uuid and procStart against /proc/<pid>/stat field 22; then screen patterns ('Do you want to proceed?', 'esc to interrupt', '· done HH:MM'). Never pane_title.
- Environment hygiene: build each child's env from an allowlist (HOME, USER, PATH, LANG, TERM, XDG_RUNTIME_DIR, SSH_AUTH_SOCK, ANTHROPIC_BASE_URL, ANTHROPIC_AUTH_TOKEN/API key, proxy vars...) and explicitly drop CLAUDECODE and CLAUDE_CODE_*. The corporate gateway setup depends on ANTHROPIC_* passing through, so an allowlist with a gateway passthrough is safer than env -i.
- Trust preflight: walk cwd ancestors in ~/.claude.json .projects and treat it as trusted if any ancestor has hasTrustDialogAccepted==true. If untrusted, ask in the adhoc UI ('Trust <dir>?') and, on yes, answer the claude dialog by detecting 'Accessing workspace:' on screen and sending Down, Enter. Avoid writing ~/.claude.json directly: it is a large file (about 200 KB) that every running claude rewrites, so concurrent writes would race (inferred).
- Run tmux with `set -g remain-on-exit on` (or a pane-died hook) so adhoc can read the exit reason: status 0 + resume hint (clean), status 1 + 'already in use'/'No conversation found' (identity error), signal 9 (crash), or status 0 + 'isn't trusted' (declined trust).
- Graceful stop of a session: send-keys -l '/exit', wait 0.5 s, send Enter, then poll pane_dead (about 1 s). Fall back to SIGHUP: killing the pane/server makes claude clean up its children and write tool_result exit 137. Use SIGKILL only as a last resort.
- Pass --permission-mode (and other launch flags) again on every --resume; they are not restored when settings.json sets a default.
- Expect first-run screens on the corporate box (theme, onboarding, API-key/gateway confirmation, the auto-mode nudge). Build the screen-dialog detector as a table of known patterns with the key sequence to answer each, and surface unknown dialogs as 'needs-input'.

FIXTURES:
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/sessions-pid-idle.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/sessions-pid-busy.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/sessions-pid-busy-tool.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/sessions-pid-waiting-permission.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/sessions-pid-idle-after.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/transcript-full-session-redacted.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/transcript-tail-after-sigkill-dangling-tool_use.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/transcript-tail-after-sighup-exit137.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/claude-json-projects-trust-subset.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/screen-trust-dialog.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/screen-permission-prompt-bash.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/screen-after-exit-resume-hint.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/screen-resume-after-sigkill.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/screen-idle-fresh.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/screen-busy-running-bash.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/fixtures/screen-auto-mode-default-nudge-dialog.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/title-status-log.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/transcript-after-sigkill.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/transcript-after-sighup.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/leakedenv-sessionpid.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/killed-tree.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/pids.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/tm
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/killtree.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/exitclaude.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/tailkeys.py
/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/mkfixtures.py

PAYLOADS:
### ~/.claude/sessions/<pid>.json (waiting on permission; machine id redacted)
{"pid":1093912,"sessionId":"b590fbd8-5d77-46a3-9ea7-7f685029144a","cwd":"/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/proj2","startedAt":1795877066094,"procStart":"13133407","version":"2.1.332","peerProtocol":1,"peerFeatures":["notify_idle","reply_across_default_dirs","artifact_yield"],"kind":"interactive","entrypoint":"cli","pidDomain":"linux:<redacted-machine-id>:pid:[4026531836]","asksForConvertedSkills":false,"tmux":"id:@9.%9","messagingSocketPath":"/run/user/1000/cc-socks/1093912.sock","name":"spike-identity","nameSource":"user","nameSince":1795877066120,"updatedAt":1795877120469,"status":"waiting","statusUpdatedAt":1795877120469,"waitingFor":"permission prompt"}
# other states seen: {"status":"idle","waitingFor":null} {"status":"busy","waitingFor":null} {"status":"waiting","waitingFor":"dialog open"}; leaked-env run: "name":"adhoc TUI 개발","nameSource":"peer"

### Transcript metadata records (~/.claude/projects/<slug>/<uuid>.jsonl)
{"type":"custom-title","customTitle":"spike-identity","sessionId":"b590fbd8-5d77-46a3-9ea7-7f685029144a"}
{"type":"agent-name","agentName":"spike-identity","sessionId":"b590fbd8-5d77-46a3-9ea7-7f685029144a"}
{"type":"last-prompt","lastPrompt":"...","leafUuid":"4c461ed5-...","sessionId":"b590fbd8-..."}
{"type":"session-owner","accountUuid":"<redacted>","organizationUuid":"<redacted>","sessionId":"b590fbd8-..."}
{"type":"system","subtype":"turn_duration","durationMs":1552,"messageCount":19,"sessionId":"b590fbd8-..."}

### SIGHUP mid-Bash -> tool_result written by claude itself
{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":"Exit code 137\n1\n2\n3\n4\n5\n6\n7\n8","tool_use_id":"toolu_..."}]},...}

### SIGKILL mid-Bash -> transcript tail (dangling)
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_01UtLiFL5q3nguVgccxCb35L","name":"Bash","input":{"command":"for i in 1 2 3 4 5 6 7 8 9 10; do echo $i; sleep 2; done",...}}]},...}   <- last line, valid JSON, newline-terminated

### Synthetic records added on --resume after SIGKILL
{"type":"user","uuid":"cdf2a840-...","parentUuid":"c8494876-...","message":{"content":[{"type":"tool_result","content":"[Tool call interrupted: the session ended before this call's result was recorded, so its outcome is unknown. Check whether it took effect before relying on it or running it again.]","is_error":true,"tool_use_id":"toolu_01UtLiFL5q3nguVgccxCb35L"}]},"toolUseResult":"[Tool call interrupted: ...]"}
{"type":"assistant","parentUuid":"cdf2a840-...","message":{"content":[{"type":"text","text":"No response requested."}]}}

### ~/.claude.json trust subset
{"projects":{"/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/proj2":{"hasTrustDialogAccepted":true,"lastGracefulShutdown":true,"lastSessionId":"b590fbd8-..."},"/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/proj2/sub":{"hasTrustDialogAccepted":false,...}}}   # sub inherits trust from proj2 (no dialog shown)
# after SIGKILL: projects[cwd].lastGracefulShutdown = false

### Exact CLI messages
Error: Session ID b590fbd8-5d77-46a3-9ea7-7f685029144a is already in use.        (exit 1; -p and interactive)
No conversation found with session ID: fab4fdaf-7890-4935-9788-553db9b43087     (exit 1)
Claude Code didn't start because this folder isn't trusted.\nRun claude again and choose Yes, or run it in another folder.   (exit 0!)
Resume this session with:\nclaude --model haiku --resume b590fbd8-5d77-46a3-9ea7-7f685029144a   (after /exit)

### Screen snippets
Trust:  " Accessing workspace:\n <abs path>\n Quick safety check: Is this a project you created or one you trust? ...\n ❯ No, exit\n   Yes, I trust this folder\n Enter to confirm · Esc to cancel"
Permission: " Bash command\n ... \n A variable in this command can't be checked before it runs\n Do you want to proceed?\n ❯ 1. Yes\n   2. Yes, and switch to auto mode · auto mode handles these prompts for you\n   3. No\n Esc to cancel · Tab to amend"
Busy: "✻ Sock-hopping… (11s · ↓ 117 tokens)" + footer "esc to interrupt"; Done: "✻ Cooked for 1s · done 11:35 PM"
Resume-after-SIGKILL: "  No result recorded for 1 call\n  ⎿  $ for i in ...\n  ⎿  Interrupted · What should Claude do instead?"
Auto-mode nudge (one-time): "  Make auto mode your default permission mode?\n  ❯ Yes, set auto mode as my default permission mode\n    No, keep bypass permissions"
```
