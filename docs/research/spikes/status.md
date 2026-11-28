# Spike: status

(Recorded 2026-11-28 on native Ubuntu 24.04, tmux 3.4, Claude Code 2.1.332.)

```text
SUMMARY:
I ran three interactive `claude --model haiku` sessions on the private tmux socket `-L spike-status` (Claude Code 2.1.332, tmux 3.4) and recorded each state: trust dialog, idle, busy, permission prompt, AskUserQuestion, finished turn, exit, resume, SIGKILL, and a pane moved with join-pane/break-pane.

**Best hook-free status source: `~/.claude/sessions/<pid>.json`.**
- Fields: `status` (idle/busy/waiting), `waitingFor` ("permission prompt" or "input needed"; absent when not waiting), `statusUpdatedAt`, `sessionId`, `name`, `procStart` and `tmux` ("<session>:@<win>.%<pane>").
- It changes within about 10–20 ms of a state change. Parsing all the files takes about 78 µs.
- `claude agents --json` gives the same status/waitingFor and skips dead pids. It costs about 110 ms and 130 MB peak RSS per call, so it suits periodic reconciliation, not tight polling.

**Sources that don't work:**
- `pane_title` stays "✳ <name>" in every state, so it cannot show status.
- No terminal notification reaches tmux (BEL, OSC 9/777), so `window_bell_flag` stays 0.
- The OSC 7501 status protocol is not used inside tmux.

**Blind spot: the trust dialog.** No sessions file and no `agents --json` entry exist until the user accepts trust. Only screen scraping sees this state. A sidebar that relies on the file alone would miss sessions blocked at the dialog.

**Matching a session to its pane:**
- When claude is the window command, the file's pid equals `pane_pid`. When a wrapper starts it (e.g. `script`), the pid is a descendant.
- The `tmux` field's pane id (`%N`) is reliable. Its window part goes stale after join-pane/break-pane (observed: still @5 after the pane moved to @4, and after break-pane to @6).
- The `tmux` field does not name the socket, so check both: the `%N` pane exists on adhoc's server, and the pid is `pane_pid` or a descendant of it.

**Keys:**
- Claude requests modifyOtherKeys mode 2 and kitty keyboard flags. tmux 3.4 honours only modifyOtherKeys.
- With default tmux settings, Ctrl+J, Alt+Enter (ESC CR) and raw `ESC[13;2u` typed at the terminal all insert a newline.
- Shift+Enter typed at the terminal only arrives as a newline after `set -s extended-keys on` plus `terminal-features '<TERM>:extkeys'` and a re-attach. I proved this with a nested tmux standing in for the terminal.
- Windows Terminal 1.25 is documented to support Shift+Enter natively through the kitty protocol. Whether it answers tmux's modifyOtherKeys request is unverified. A WT `sendInput` binding of `ESC[13;2u` on Shift+Enter is the safe fallback.
- Every tested Alt root binding works with extended-keys on or off. The exceptions are `M-[` and `M-]`: their escape sequences open CSI and OSC sequences, so they get delayed or swallowed.

I cleaned up both tmux servers. None of the four claude processes I started is still running, and none left orphaned MCP child processes.

RECIPES:
## Start a private tmux server with a clean env, so Claude/daemon env vars do not leak into children
env -i HOME=$HOME USER=$USER LOGNAME=$USER SHELL=/bin/bash PATH=$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin TERM=xterm-256color COLORTERM=truecolor LANG=en_US.UTF-8 \
  tmux -L spike-status -f /dev/null new-session -d -s spike -x 160 -y 45 -c <workdir>
## Launch claude as the window process with a known session id and capture the pane/window ids
SID=$(python3 -c 'import uuid;print(uuid.uuid4())')
tmux -L spike-status new-window -d -n cc -c <workdir> -P -F '#{pane_id} #{window_id}' "claude --model haiku -n spike-status --session-id $SID"
tmux -L spike-status display -p -t %1 '#{pane_pid} #{pane_current_command} #{pane_title} #{alternate_on}'
## Accept the workspace-trust dialog
tmux -L spike-status capture-pane -p -t %1 | grep -q 'Yes, I trust this folder' && { tmux -L spike-status send-keys -t %1 Down; sleep 0.5; tmux -L spike-status send-keys -t %1 Enter; }
## Read hook-free status for a pane (sessions file), with PID-reuse-safe liveness
P=$(tmux -L spike-status display -p -t %1 '#{pane_pid}')
jq -c '{sessionId,status,waitingFor,statusUpdatedAt,tmux,name,procStart}' ~/.claude/sessions/$P.json
# liveness: /proc/<pid>/stat field 22 must equal procStart
[ "$(awk '{print $22}' /proc/$P/stat 2>/dev/null)" = "$(jq -r .procStart ~/.claude/sessions/$P.json)" ] && echo alive
## Map all live sessions to panes on adhoc's own server (use the pane-id part of 'tmux', check the pid against pane_pid)
tmux -L adhoc list-panes -a -F '#{pane_id} #{pane_pid}'   # authoritative pane list
for f in ~/.claude/sessions/*.json; do jq -r 'select(.kind=="interactive") | [.pid, (.tmux//"" | sub("^.*\\.";"")), .sessionId, .status, (.waitingFor//"")] | @tsv' $f; done
# accept a match only if pane_id exists AND (pid == pane_pid OR pid is a descendant of pane_pid)
## Sample status quickly across a turn (cheap poll)
tmux -L spike-status send-keys -t %1 -l 'Run with Bash: sleep 20; echo done'; tmux -L spike-status send-keys -t %1 Enter
for i in $(seq 8); do jq -c '{status,waitingFor,statusUpdatedAt}' ~/.claude/sessions/$P.json; tmux -L spike-status capture-pane -p -t %1 | grep -v '^\s*$' | tail -3; sleep 1; done
## Measure claude agents --json cost
for n in 1 2 3; do /usr/bin/time -v claude agents --json >/dev/null 2>t$n.txt; grep -E 'Elapsed|Maximum resident' t$n.txt; done
## Capture the raw terminal modes and OSC/BEL output of claude (for status/notification/key analysis)
tmux -L spike-status new-window -d "bash -c 'script -q -f -O /path/typescript -c \"claude --model haiku --session-id $SID --permission-mode default\"'"
# then grep the typescript for ESC[>4;  ESC[>5u  OSC 0/9/777/7501  and standalone BEL
## Simulate the user's terminal with a nested tmux to test real key paths (Shift+Enter, Alt bindings)
env -i HOME=$HOME PATH=/usr/bin:/bin TERM=xterm-256color tmux -L spike-status-outer -f /dev/null new-session -d -s outer -x 150 -y 40 "env -u TMUX tmux -L spike-status attach -t spike:3"
tmux -L spike-status list-clients -F '#{client_termfeatures}'   # look for extkeys
tmux -L spike-status-outer send-keys -t outer S-Enter            # real-path keypress
tmux -L spike-status-outer send-keys -t outer -l "$(printf '\033[13;2u')"   # raw terminal bytes (like WT sendInput)
## tmux settings for adhoc's server (Shift+Enter passthrough, fast Esc/Alt parsing)
set -s escape-time 10
set -s extended-keys on
set -as terminal-features 'xterm*:extkeys'
set -g focus-events on
set -g allow-passthrough on
# client must detach/re-attach after changing terminal-features; claude must be restarted
## Windows Terminal fallback so Shift+Enter inserts a newline through tmux 3.4 (observed: raw ESC[13;2u -> newline even with default tmux settings)
// settings.json -> "actions": [ { "command": { "action": "sendInput", "input": "\u001b[13;2u" }, "id": "User.ShiftEnterCSIu" } ], "keybindings": [ { "keys": "shift+enter", "id": "User.ShiftEnterCSIu" } ]
// optionally free Alt+Enter: { "id": "unbound", "keys": "alt+enter" }
## Recommended conflict-free tmux root-table bindings (no prefix)
bind -n M-j  run 'adhoc ctl next'        # next session      FREE (Claude: Alt+J unbound; WT: none)
bind -n M-k  run 'adhoc ctl prev'        # prev session      FREE
bind -n M-1  run 'adhoc ctl jump 1'      # ... through M-9   FREE (observed working; WT uses ctrl+alt+N and ctrl+shift+N, not alt+N)
bind -n M-s  run 'adhoc ctl focus-sidebar'  # FREE
bind -n M-n  run 'adhoc ctl new'         # FREE (Claude: Alt+N unbound)
bind -n M-x  run 'adhoc ctl palette'     # FREE (M-Space conflicts: WT system menu)
bind -n M-?  run 'adhoc ctl help'        # FREE (observed working); alias M-/
bind -n M-r  run 'adhoc ctl hosts'       # FREE
bind -n M-e  run 'adhoc ctl reports'     # FREE
bind -n M-g  run 'adhoc ctl git'         # FREE (Claude docs use meta+g only as a user-rebind example)
bind -n M-a  run 'adhoc ctl orchestrate-toggle'  # FREE
bind -n M-z  resize-pane -Z              # zoom, FREE (observed)
bind -n M-q  detach-client               # FREE
# AVOID: M-p (Claude model picker), M-o (fast mode), M-t (thinking), M-v (image paste on WSL), M-b/M-f/M-d/M-y (Claude readline, not remappable), M-m, M-Up/M-Down (Claude diff/agents + WT focus), M-Left/M-Right (WT focus), M-S-arrows (WT resize), M-S-d/M-S--/M-S-+ (WT split), M-Enter (WT fullscreen + Claude newline), M-Space (WT system menu), M-F4, M-Tab (OS), M-[ / M-] (escape-sequence introducers, observed broken), C-b (tmux prefix + Claude background), C-a, any ctrl+shift+* (WT), ctrl+alt+1..8 (WT tabs)

GOTCHAS:
- The trust dialog is invisible to both hook-free sources: no sessions/<pid>.json and no agents --json entry until trust is accepted. Its default highlighted option is 'No, exit', so pressing Enter blindly kills the session.
- The sessions-file 'tmux' field is a startup snapshot. After join-pane/swap-pane/break-pane the window id is wrong; only the %pane id part stays valid. It also has no socket path, so pane ids from the default server can collide with adhoc's.
- Stale sessions/<pid>.json survives a SIGKILL or crash (and likely a WSL shutdown) with its last status. Always check /proc/<pid>/stat field 22 == procStart before trusting a file; `claude agents --json` already filters these out.
- pane_title does not reflect status (always '✳ <name>'), and inside tmux Claude sends no BEL/OSC notification by default, so bell/activity monitoring is useless for status.
- Claude runs in the alternate screen with mouse tracking on. tmux scrollback does not accumulate the conversation, and with `mouse on` the wheel goes to Claude, not tmux copy-mode.
- capture-pane: the prompt glyph is '❯' + NBSP (U+00A0), not a space. Dim ghost-text prompt suggestions look like typed text unless you use `capture-pane -e` and check for SGR 2.
- `tmux send-keys S-Enter` is not a valid test of real typing. It produces ESC[13;2u whenever the pane requested modifyOtherKeys, even with extended-keys off, and falls back to typing the literal text 'S-Enter' when the key cannot be encoded.
- For real typing, Shift+Enter needs `extended-keys on` + `terminal-features '<TERM>*:extkeys'` + a client re-attach + a Claude restart, AND an outer terminal that supports modifyOtherKeys. Whether Windows Terminal 1.25 (which supports kitty) answers modifyOtherKeys is unverified. Ctrl+J and '\'+Enter always work.
- Ctrl+Enter submits immediately when Claude is idle (chat:sendNow). Don't map newline helpers to it.
- tmux escape-time defaults to 500 ms. It delays Esc in Claude, and M-[ only resolved after the timeout. M-] (ESC ], the OSC introducer) was swallowed entirely.
- In tmux commands, 'M-;' must be escaped as 'M-\;'; otherwise ';' is parsed as a command separator ('unknown key: M-').
- `tmux display-message -p -t <missing target>` exits 0. It silently falls back to the current pane for index targets and prints empty for @/% ids. Use list-panes or has-session to check existence.
- Starting tmux or claude from inside a Claude Code session leaks CLAUDECODE, CLAUDE_CODE_* and CLAUDE_PID env vars into children (and into the tmux global environment, which persists). Another track's child apparently picked up the parent's session name; scrub the env.
- On this machine user settings default to bypassPermissions. Pass --permission-mode explicitly when a test (or adhoc) depends on permission prompts. In manual mode, read-only-ish Bash (sleep/echo) still runs without a prompt.
- Each claude process also starts the user's plugin MCP servers. Here that was about 955 MB RSS per idle session versus about 300 MB for claude alone, which matters at 20 concurrent sessions.
- `claude agents --json` reads 130 MB peak RSS per invocation. Avoid running it per session or per second.
- When remain-on-exit is on, a dead pane keeps its old #{pane_current_command} (e.g. 'claude' or 'bash'); use #{pane_dead} instead.

RECS:
- Make ~/.claude/sessions/*.json (watched with fsnotify/inotify on the directory) the primary hook-free status source. Map status idle/busy/waiting plus waitingFor ('permission prompt' -> needs-permission, 'input needed' -> needs-input). Derive 'done' as a busy->idle transition (statusUpdatedAt) not yet seen by the user.
- Treat a session as live only if /proc/<pid>/stat starttime == procStart. Match a file to a pane by checking that the %pane id from the 'tmux' field exists on adhoc's own server AND the pid is pane_pid or a descendant of it. Ignore the session/window part of the field.
- Run `claude agents --json` only as a slow reconciliation pass (e.g. every 15–30 s, or on demand) and for listing background sessions (kind 'background', field 'state').
- Keep a cheap screen-scrape fallback, run only on panes with no sessions file or with stale status, using fixtures/screen_patterns.json: 'Yes, I trust this folder' (trust), 'esc to interrupt' (busy), 'Do you want to proceed?' (permission), 'Enter to select · ↑/↓ to navigate' (question). Better still, pre-trust project dirs so new sessions never block on the trust dialog.
- Launch claude directly as the tmux window command (no shell or wrapper), so pane_pid == claude pid and pane_current_command == 'claude'. Pass --session-id at launch and --resume <uuid> -n <name> after reboot (sessionId is preserved). Use remain-on-exit on to catch the 'Resume this session with:' line and the exit status.
- Scrub the environment when starting the tmux server and each claude window: drop CLAUDECODE, CLAUDE_CODE_* (except settings adhoc means to set), CLAUDE_PID, CLAUDE_JOB_DIR and CLAUDE_EFFORT, and keep ANTHROPIC_BASE_URL and auth variables for the in-house gateway.
- tmux server options: escape-time 10, extended-keys on, terminal-features 'xterm*:extkeys', focus-events on, allow-passthrough on. Keep target references as %pane / @window ids, and use list-panes rather than display-message to check existence.
- Root-table bindings (all free in Claude Code defaults, Windows Terminal defaults and tmux defaults): M-j/M-k next/prev, M-1..M-9 jump, M-s sidebar, M-n new, M-x palette, M-? (alias M-/) help, M-r hosts, M-e reports, M-g git, M-a orchestrate toggle, M-z zoom, M-q detach. Avoid M-p/M-o/M-t/M-v/M-b/M-f/M-d/M-y/M-m (Claude), M-arrows/M-S-arrows/M-S-d/M-S--/M-S-+/M-Enter/M-Space/M-F4 (Windows Terminal), M-Tab (OS), M-[ and M-] (escape-sequence introducers), and C-b/C-a.
- Have `adhoc doctor` / `setup-wsl` print a Windows Terminal snippet: a shift+enter sendInput of "\u001b[13;2u" (observed to produce a newline through tmux 3.4 even with default settings), and optionally unbind alt+enter. Tell users Ctrl+J and '\'+Enter always work.
- Offer per-session MCP profiles (--strict-mcp-config --mcp-config <file>) to cap memory at 20 sessions × ~10 agents: about 0.3 GB per bare claude versus about 1 GB with typical plugin MCP servers.
- Give adhoc a 'display notification' path of its own (sidebar badge + optional tmux display-message or Windows toast via the hooks plugin). Claude's built-in terminal notifications do nothing inside tmux unless preferredNotifChannel=terminal_bell is set.

FIXTURES:
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/state_T_trust_dialog.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/state_A_idle.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/state_B_busy.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/state_C_permission_prompt.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/state_C2_ask_user_question.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/state_D_idle_after_turn.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/state_D2_idle_after_perm.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/sessions_pid_stale_after_sigkill.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/agents_json_mixed_list.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/agents_json_background_entry.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/screen_patterns.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/terminal_modes_observed.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/newline_key_matrix.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/fixtures/tmux_root_bind_test.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/raw/E_after_exit.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/raw/B_busy.poll.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/raw/C_perm.poll.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/raw/C_after_approve.poll.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/raw/keytest.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/raw/typescript2
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/raw/agents_time1.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/raw/treerss_idle.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/snap.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/keytest.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/bindtest.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-status/mkfixtures.py

PAYLOADS:
### sessions/<pid>.json — state C (permission prompt), Claude Code 2.1.332 (messagingSocketPath removed, pidDomain redacted)
{"pid":1058994,"sessionId":"fea0bc72-8a18-4837-b471-a7b87fc67a0a","cwd":"/home/user/.claude/jobs/1eda59e7/tmp/spike-status/work","startedAt":1795876445543,"procStart":"13067555","version":"2.1.332","peerProtocol":1,"peerFeatures":["notify_idle","reply_across_default_dirs","artifact_yield"],"kind":"interactive","entrypoint":"cli","pidDomain":"<redacted>","asksForConvertedSkills":false,"tmux":"spike:@1.%1","name":"spike-status","nameSource":"user","nameSince":1795876445545,"updatedAt":1795876530884,"status":"waiting","statusUpdatedAt":1795876530884,"waitingFor":"permission prompt"}

### sessions/<pid>.json — idle/busy differ only in status/updatedAt/statusUpdatedAt; no waitingFor key
"status":"busy","statusUpdatedAt":1795876494744   |   "status":"idle","statusUpdatedAt":1795876516988

### claude agents --json — interactive entries
waiting(permission): {"pid":1058994,"cwd":".../work","kind":"interactive","startedAt":1795876445543,"sessionId":"fea0bc72-...","name":"spike-status","status":"waiting","waitingFor":"permission prompt"}
waiting(AskUserQuestion): {..."status":"waiting","waitingFor":"input needed"}
busy: {..."status":"busy"}      idle: {..."status":"idle"}
trust dialog: []  (no entry)    after /exit or SIGKILL: []

### claude agents --json — background entry (redacted)
{"cwd":"<redacted-cwd>","id":"<redacted>","kind":"background","name":"<redacted-name>","pid":716372,"sessionId":"<redacted>","startedAt":1795850488167,"state":"working","status":"busy"}

### tmux formats per state (all states identical apart from cursor)
pane_pid=1058994 pane_current_command=claude pane_title=✳ spike-status pane_dead=0 window_activity_flag=0 window_bell_flag=0 alternate_on=1
dead (remain-on-exit on, /exit): pane_dead=1 pane_dead_status=0 pane_title=''      dead (SIGKILL): pane_dead=1 pane_dead_signal=9

### Screen tails (capture-pane -p, last non-empty lines; '❯' is followed by NBSP)
busy:
  ● Sleeping 20 seconds then printing done · 10s
    ⎿  $ sleep 20; echo done (11s)
       (ctrl+b ctrl+b (twice) to run in background)
  ✢ Accomplishing… (12s · ↓ 88 tokens)
  ❯ 
    ⏸ manual mode on · esc to interrupt
permission:
   Bash command
   touch y.txt && ls -l y.txt
   │ Claude requested permissions to edit /…/work/y.txt which is a sensitive file.
   Do you want to proceed?
   ❯ 1. Yes
     2. Yes, and always allow access to … from this project
     3. Yes, and switch to auto mode · auto mode handles these prompts for you
     4. No
   Esc to cancel · Tab to amend
question:
   ☐ Color / Red or blue? / ❯ 1. Red / 2. Blue / 3. Type something. / 4. Chat about this
  Enter to select · ↑/↓ to navigate · Esc to cancel
idle after turn:
  ● The command finished and printed done. It waited 20 seconds first.
  ✻ Baked for 22s · done 11:35 PM
  ❯ 
    ⏸ manual mode on · ? for shortcuts
exit (remain-on-exit on):
  Resume this session with:
  claude --model haiku --permission-mode default --resume e4880930-29bd-4efc-a5e6-ed3bfe2aec9b
  Pane is dead (status 0, Sat Nov 28 23:39:57 2026)

### Raw keyboard bytes (od -c) seen by an app that sent ESC[>4;1m, tmux 3.4 extended-keys off
send-keys S-Enter -> 033 [ 1 3 ; 2 u ; M-Enter -> 033 \r ; C-j -> \n
(no request from the app) send-keys S-Enter -> literal "S-Enter" text
```
