# Spike: tmux

(Recorded 2026-11-28 on native Ubuntu 24.04, tmux 3.4, Claude Code 2.1.332.)

```text
SUMMARY:
tmux 3.4 layout mechanics for adhoc, checked with a real claude (2.1.332, --model haiku), sockets spike-tmux and spike-tmux-outer.

WHAT WORKS
- Showing a session: `swap-pane -d` with a placeholder pane is the robust approach.
  - One swap when the slot shows the placeholder. Otherwise two swaps chained in one tmux call: the current pane goes home, the new one comes in.
  - pane_id, PID, pane options (@adhoc_sid) and the process all move together.
  - The layout and the 30-col sidebar never change. Window ids stay stable and each session keeps its home window.
- Claude repaints cleanly after resizes, including 12 swaps while it was streaming. It runs on the alternate screen (alternate_on=1, history_size=0).
- join-pane/break-pane is worse:
  - window ids change on every move;
  - there are in-between resizes (claude briefly 84 cols, or the sidebar at 200 cols);
  - the wrong order gives the sidebar 115 cols.
- Pre-sizing hidden session windows to the slot size means a swap triggers no resize signal at all. Do it per window (`set -w -t @W window-size manual` + `resize-window`).
- Keeping the sidebar at 30 cols when the client resizes:
  - a window-scoped `window-resized` hook on the main window works;
  - a `client-resized` hook does not;
  - with no hook, the sidebar went 30→10→1→51.
- Pane death: `pane-died` fires with correct #{pane_id}, status and signal. `respawn-pane -k` keeps the pane_id and its options.
- E2E harness works:
  - an outer private tmux server runs `env -u TMUX tmux -L <inner> attach` in a fixed 200x50 pane;
  - outer `send-keys` drives Alt bindings, Hangul `M-ㅓ` bindings, popups and menus;
  - outer `capture-pane` is exactly what the user sees.
- All tested options are accepted except extended-keys-format (needs 3.5) and pane-scrollbars (needs 3.6).
- With `extended-keys on`, Shift+Enter reaches claude as a newline. Alt+Enter gives a newline even with it off.
- Speed: a CLI tmux call is about 2-2.4ms (p50) for a swap or `list-panes -a` with 30 panes. A persistent control-mode client is about 0.35-0.85ms, and `-f ignore-size,no-output` stops it from resizing windows. Control-mode format subscriptions (`refresh-client -B`) give a push stream of pane title and option changes.

PROBLEMS FOUND
1. Server crash: `set -g window-size manual` followed by `new-window` crashes the 3.4 server, which kills claude and every other pane.
2. Hook feedback loop:
   - If the main window's window-resized hook resizes the main window, the hooks feed each other in a loop.
   - The server spun at about 47% CPU and spawned 9,391 run-shell children.
   - Every CLI client then hung, and `timeout` (SIGTERM) could not stop them.
3. Leaked environment: the tmux server copies the launching process's environment, including CLAUDECODE=1 and the CLAUDE_CODE_* messaging socket and token. adhoc must start the server with a cleaned environment.
4. Blocking calls: `display-popup` and `display-menu` run from a CLI client block until they are closed.
5. Wrong ids in hooks: in pane-exited and window-unlinked, #{pane_id} and #{window_id} point at the wrong pane (%0/@0). Use #{hook_pane} and #{hook_window}.
6. Name matching: `-t name` targets fuzzy-match other windows once the named one is gone. Always use %/@ ids.
7. terminal-features: `set -s terminal-features X` replaces the defaults. Use `set -as` to append.
8. Escape lag: a lone Escape waits for escape-time, which defaults to 500ms.
9. Literal key names: harness `send-keys S-Enter` gets typed as the text "S-Enter" unless the inner server has extended-keys on.
10. Claude first-run dialogs:
    - the trust dialog's cursor starts on "No, exit", so it needs Down then Enter;
    - a second dialog, "Make auto mode your default permission mode?", appears once; I chose "No, keep bypass permissions";
    - neither appears on the next launch in the same folder.
11. Typing too early: keys sent while claude was still starting lost the first Enter, so two lines were submitted as one prompt.

NOT ANSWERED
- Whether claude's pane title changes while it is working. The turn took about 1s and the subscription polls about once a second.
- Whether Windows Terminal honours the extended-key mode tmux asks for (WSL path, not available here).
- Whether display-popup sent over control mode would block other control-mode commands.

RECIPES:
## Start the private adhoc server with a clean environment and the candidate config (prevents CLAUDECODE / CLAUDE_CODE_* / the messaging token leaking into claude panes)
env -i HOME="$HOME" USER="$USER" LOGNAME="$USER" SHELL=/bin/bash PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin" LANG=en_US.UTF-8 TERM=xterm-256color COLORTERM=truecolor \
  tmux -L adhoc -f /path/adhoc.tmux.conf new-session -d -s adhoc -n main -x 200 -y 50 -c "$DIR" 'adhoc sidebar'
# Alternative for an already running server: tmux -L adhoc set-environment -gu CLAUDECODE  (repeat for each CLAUDE_CODE_* variable and AI_AGENT)
# Add WSL variables you need explicitly: -e WSL_DISTRO_NAME=… or keep them in the env -i list.
## Build the layout: sidebar (30 cols) plus slot placeholder; record ids in server options
SB=$(tmux -L adhoc display -p -t adhoc:main '#{pane_id}')
P=$(tmux -L adhoc split-window -h -P -F '#{pane_id}' -t $SB 'adhoc placeholder')   # placeholder must never exit (e.g. exec sleep infinity)
tmux -L adhoc resize-pane -t $SB -x 30
MAINW=$(tmux -L adhoc display -p -t $SB '#{window_id}')
tmux -L adhoc set -g @adhoc_mainw $MAINW \; set -g @adhoc_placeholder $P \; set -g @adhoc_shown $P
tmux -L adhoc set -p -t $SB @adhoc_role sidebar \; set -p -t $P @adhoc_role placeholder
tmux -L adhoc set -w -t $MAINW automatic-rename off
## Create a session window pre-sized to the slot, so later swaps cause no resize
read W H < <(tmux -L adhoc display -p -t "$(tmux -L adhoc show -gv @adhoc_shown)" '#{pane_width} #{pane_height}')
PANE=$(tmux -L adhoc new-window -d -P -F '#{pane_id}' -t adhoc -n "$NAME" -c "$CWD" "claude --session-id $UUID …")
WIN=$(tmux -L adhoc display -p -t $PANE '#{window_id}')
tmux -L adhoc set -w -t $WIN window-size manual \; resize-window -t $WIN -x $W -y $H \; set -p -t $PANE @adhoc_sid $UUID
# NEVER: tmux set -g window-size manual  (the 3.4 server crashes on the next new-window)
## Show, switch or hide a session (placeholder chain, one tmux call each)
# P = @adhoc_placeholder, CUR = @adhoc_shown, NEW = target pane id
# slot currently shows the placeholder:
tmux -L adhoc swap-pane -d -s $NEW -t $P \; set -g @adhoc_shown $NEW
# switch:
tmux -L adhoc swap-pane -d -s $CUR -t $P \; swap-pane -d -s $NEW -t $P \; set -g @adhoc_shown $NEW
# hide:
tmux -L adhoc swap-pane -d -s $CUR -t $P \; set -g @adhoc_shown $P
# Focus: the pane swapped in becomes active if the slot was active. Focus the sidebar with select-pane -t $SB and the slot with select-pane -t $NEW.
## Keep the sidebar at 30 cols and hidden windows matched to the slot when the terminal resizes
tmux -L adhoc set-hook -w -t $MAINW window-resized "resize-pane -t $SB -x 30 ; run-shell -b 'adhoc _resync'"
# _resync must: read the slot size; skip if width < 20; list with a NON-space delimiter:
#   list-panes -a -F '#{window_id}|#{@adhoc_sid}|#{window_width}x#{window_height}'
# and resize-window only windows whose id != $MAINW. Resizing main from here caused an endless hook loop.
# Better in Go: watch control-mode '%layout-change @MAINW …' and resize directly, with no shell spawn.
# Do NOT use client-resized: it fires before the window resize.
## Pane death and respawn
set -g remain-on-exit on
set -g remain-on-exit-format '#[fg=red]session exited (status #{pane_dead_status}#{?pane_dead_signal, signal #{pane_dead_signal},}) - press M-r to resume'
set-hook -g pane-died 'run-shell -b "adhoc event died #{hook_pane} #{@adhoc_sid} #{pane_dead_status} #{pane_dead_signal}"'
set-hook -g pane-exited 'run-shell -b "adhoc event exited #{hook_pane}"'     # #{pane_id} is WRONG here
set-hook -g window-unlinked 'run-shell -b "adhoc event wclose #{hook_window}"' # #{window_id} is WRONG here
# resume in place (keeps pane_id and @adhoc_sid):
tmux -L adhoc respawn-pane -k -t %N -c "$CWD" "claude --resume $UUID"
## Root-table (no prefix) bindings that work whatever the Korean IME state
# 2-beolsik positions: h=ㅗ j=ㅓ k=ㅏ l=ㅣ n=ㅜ p=ㅔ s=ㄴ r=ㄱ q=ㅂ w=ㅈ e=ㄷ
tmux -L adhoc bind -n M-j run-shell -b 'adhoc nav next'
tmux -L adhoc bind -n M-ㅓ run-shell -b 'adhoc nav next'
tmux -L adhoc bind -n M-k run-shell -b 'adhoc nav prev'
tmux -L adhoc bind -n M-ㅏ run-shell -b 'adhoc nav prev'
# Do NOT bind M-Enter: claude uses Alt+Enter for newline.
# Use run-shell -b, or redirect output, so errors don't open view-mode over the active pane.
## Popup and menu from adhoc code (non-blocking)
CL=$(tmux -L adhoc list-clients -F '#{client_name}' | head -1)
tmux -L adhoc display-popup -c "$CL" -E -w 80% -h 80% -T ' adhoc ' 'adhoc palette' &   # BLOCKS until closed unless backgrounded
tmux -L adhoc display-menu -c "$CL" -T '#[align=centre] adhoc ' -x C -y C 'New session' n "run-shell -b 'adhoc new'" 'Kill session' k "run-shell -b 'adhoc kill'" '' 'Close' q '' &
tmux -L adhoc display-popup -c "$CL" -C    # close a popup programmatically
# From a key binding (bind -n M-p display-popup -E …) there is no blocking problem.
## Status-line updates
set -g status-right-length 80
set -g status-right '#{@adhoc_status} #[fg=colour244]%H:%M'
tmux -L adhoc set -g @adhoc_status 'W:3 I:1 D:0'    # redraws immediately; refresh-client -S optional
## Candidate tmux 3.4 config (all lines accepted; see fixtures/adhoc.tmux.conf)
set -s escape-time 10
set -s extended-keys on
set -as terminal-features 'xterm*:extkeys'
set -as terminal-features 'tmux*:extkeys'
set -s focus-events on
set -s set-clipboard on
set -s exit-empty off
set -g default-terminal tmux-256color
set -g allow-passthrough on
set -g mouse on
set -g history-limit 50000
set -g status-interval 5
set -g remain-on-exit on
set -g allow-rename off
set -g automatic-rename off
set -g detach-on-destroy off
set -g popup-border-lines rounded
set -g menu-border-lines rounded
set -g menu-selected-style 'bg=colour33,fg=white'
# Also accepted: allow-passthrough all, extended-keys always, set-clipboard external, popup-style, popup-border-style, menu-style, menu-border-style, pane-border-lines heavy, pane-border-indicators colour, update-environment, copy-command, prompt-history-limit, fill-character, scroll-on-clear, aggressive-resize
# Rejected by 3.4: extended-keys-format, pane-scrollbars
## E2E harness: real attached client inside an outer private tmux; drive keys and read the screen
env -i HOME="$HOME" PATH="$HOME/.local/bin:/usr/bin:/bin" LANG=en_US.UTF-8 TERM=xterm-256color \
  tmux -L adhoc-e2e -f /dev/null new-session -d -s harness -x 200 -y 50 'env -u TMUX tmux -L adhoc attach -t adhoc'
tmux -L adhoc-e2e set -g status off \; set -g remain-on-exit on \; set -s escape-time 0
# re-attach (needed after changing terminal-features or extended-keys, which are read at attach time):
tmux -L adhoc-e2e respawn-pane -k -t harness 'env -u TMUX tmux -L adhoc attach -t adhoc'
# drive:
tmux -L adhoc-e2e send-keys -t harness M-j
tmux -L adhoc-e2e send-keys -t harness M-ㅓ
tmux -L adhoc-e2e send-keys -t harness -l 'text'
tmux -L adhoc-e2e send-keys -t harness S-Enter   # only works when the inner server has extended-keys on
# observe:
tmux -L adhoc-e2e capture-pane -p -t harness        # add -e for colours
# resize the user's terminal:
tmux -L adhoc-e2e resize-window -t harness -x 160 -y 40
# Poll for state changes (e.g. @adhoc_shown) instead of sleeping. Wait > escape-time after Escape. Wrap every tmux call in `timeout -s KILL 5`.
## Persistent control-mode client for the Go daemon (fast commands plus event stream)
tmux -L adhoc -C attach -t adhoc -f ignore-size,no-output
# Read and discard the initial '%begin <ts> <n> 0'…'%end' block and '%session-changed' BEFORE sending commands.
# Match replies by the command number in '%begin <ts> <num> 1'.
# Subscribe to pane state: refresh-client -B 'st:%*:#{pane_title}|#{pane_dead}|#{@adhoc_state}'
#   → '%subscription-changed st $0 @3 3 %4 : ✳ Claude Code|0|' (about 1s polling)
# Events seen: %window-pane-changed, %layout-change, %window-add, %window-renamed, %unlinked-window-close, %exit.
# No event exists for global @options or pane death; use the pane-died hook or a pane_dead subscription.
## Drive a real interactive claude in tmux reliably
# first run in a new folder:
#   trust dialog: send-keys Down; send-keys Enter
#   auto-mode dialog: send-keys Down; send-keys Enter  (= 'No, keep bypass permissions')
# Ready when capture-pane shows '❯ ' plus the footer line, AND the pane has been quiet for ~1s after startup (typing too early lost an Enter).
tmux -L S send-keys -t %P -l 'prompt' ; sleep 0.5 ; tmux -L S send-keys -t %P Enter
# Never send Escape twice on an empty prompt: it opens claude's rewind picker. Clear input with C-u (repeat).
# Prefer passing the first prompt as a CLI argument instead of send-keys.

GOTCHAS:
- CRASH: `set -g window-size manual` then any `new-window` kills the tmux 3.4 server and every claude in it. Only set window-size manual per window after the window exists.
- Hook loop: a window-resized hook that resizes the window it fires on (directly or through a script) loops. The server spun, spawned 9,391 run-shell children, and stopped answering clients. Exclude the main window id explicitly and ignore degenerate sizes (< 20 cols).
- Use a non-space delimiter ('|') in -F formats. An empty user option (#{@adhoc_sid}) shifts whitespace-split fields, which is what caused the loop above.
- If the server spins, tmux CLI clients hang and ignore SIGTERM. Wrap every call in `timeout -s KILL N`, and have Go use context deadlines plus SIGKILL. Recovery is `kill -TERM <server pid>`.
- The server's global environment is a snapshot of the launching process (CLAUDECODE=1, CLAUDE_CODE_MESSAGING_TOKEN, etc.). Start it under `env -i …` or unset those variables, otherwise claude panes think they are child sessions.
- display-popup and display-menu run from a CLI client block until closed, and the popup stays open even if that client is killed. Run them in the background, from a key binding, or close with `display-popup -C`.
- pane-exited and window-unlinked: #{pane_id} and #{window_id} resolve to the wrong objects (%0/@0). Use #{hook_pane} and #{hook_window}. In pane-died, #{pane_id} is fine but #{hook_window} is empty.
- Name targets fuzzy-match: `-t adhoc:c0` silently hit another window once c0 was gone. Always use %pane, @window and $session ids.
- `set -p @opt v` without -t sets the option on the current pane (here the sidebar). Always pass -t.
- `set -s terminal-features 'xterm*:extkeys'` wipes the defaults (clipboard, ccolour, cstyle, focus, title). Use `set -as`. terminal-features and extended-keys are read when the client attaches, so re-attach after changing them.
- Harness: send-keys of a key the pane can't encode (S-Enter with extended-keys off) is typed as literal text ('S-Enter'). Tests would silently send garbage.
- A lone Escape is only recognised after escape-time (500ms default). Set escape-time 10 (0 also works) and wait longer than escape-time in tests.
- Never bind M-Enter in the root table: claude uses Alt+Enter for newline, and with extended-keys off it is the only newline key besides '\'+Enter.
- Double Escape on an empty claude prompt opens the rewind/message picker. Clear input with C-u in automation.
- Typing into claude right after launch can lose the Enter, so lines merge into one prompt. Wait for a stable ready screen plus about 1s, put a gap before Enter, or pass the first prompt on the command line.
- Claude runs on the alternate screen (history_size=0), so its output does not survive exit. A dead claude pane shows only the remain-on-exit-format line, and capture-pane only ever returns the visible screen.
- Claude's first-run dialogs (trust; auto-mode) default to the negative or global-changing option. Answer explicitly (Down then Enter both times) and expect them only once per folder or account.
- New-window, break-pane -n and rename-window turn off automatic-rename, so name-from-option tricks only work for windows created without -n.
- A run-shell binding that fails puts the active pane into view-mode showing the error, and the slot looks frozen. Use run-shell -b, log errors elsewhere, or cancel with `send-keys -X -t %P cancel`.
- client-resized fires before the window resize. Pin the sidebar from window-resized instead.
- join-pane/break-pane churns window ids, causes in-between resizes, and gives freed space to the sidebar. Avoid it for show/hide.
- A control-mode client must use `-f ignore-size` or it can shrink windows (its default size is 80x). Drain the initial %begin/%end attach block before matching replies, or match by command number.
- Control-mode subscriptions poll about once a second. Global @option changes produce no event, and there is no built-in pane-died notification, so keep the pane-died hook.
- Ubuntu's tmux puts each pane in its own systemd scope, but pane processes still die with the server. Session persistence must rely on claude --resume <uuid>.
- Window size with no client attached comes from new-session -x/-y. Once a client attaches, main follows it (latest), but hidden windows keep their size until they are viewed or resized. Sizes include the status line (200x50 client → 200x49 window).

RECS:
- Use swap-pane with a dedicated placeholder pane in the main slot (the chain recipe). It is atomic, keeps layout, sidebar and window ids stable, and gives each session a fixed home window. Track everything by pane_id plus the @adhoc_sid pane option, never by window name or index.
- Pre-size every session window to the slot size (per-window `window-size manual` + resize-window) so swaps cause zero resizes and no claude repaint. Resync on main-window resize, preferably from the Go daemon reacting to control-mode `%layout-change @MAIN`, not a shell hook. Never set window-size manual globally.
- Pin the sidebar width with a window-scoped hook on the main window only: `set-hook -w -t @MAIN window-resized 'resize-pane -t %SB -x 30'`. Or do it from Go on %layout-change for @MAIN. Do not use client-resized.
- Talk to tmux from Go mainly through one persistent control-mode client (`-C attach -f ignore-size,no-output`). Commands take under 1ms, and the same connection streams %window-pane-changed, %layout-change, %window-add, %unlinked-window-close and %subscription-changed. Subscribe to `#{pane_title}|#{pane_dead}|#{@adhoc_state}` as a cheap fallback status source. Keep a fork-per-command CLI path (about 2ms per call) as a fallback, with hard SIGKILL timeouts.
- Start the adhoc server under `env -i` with an explicit allow-list (HOME, USER, SHELL, PATH, LANG, TERM, COLORTERM, plus the gateway's ANTHROPIC_* variables and WSL_* if needed) so CLAUDECODE / CLAUDE_CODE_* never leak into managed claude sessions.
- Config baseline: escape-time 10, extended-keys on, terminal-features appended with `xterm*:extkeys` (and `tmux*:extkeys` for the harness), remain-on-exit on with an informative remain-on-exit-format, mouse on, allow-passthrough on, set-clipboard on, focus-events on, history-limit 50000, automatic-rename off, detach-on-destroy off.
- Keybindings: bind every global Alt shortcut twice, Latin and Hangul 2-beolsik jamo (M-j and M-ㅓ, M-k and M-ㅏ, …), using `run-shell -b` or a direct tmux command. Never bind M-Enter. Avoid keys claude itself uses with Alt.
- Lifecycle: use the pane-died hook (with #{hook_pane}/#{@adhoc_sid}/#{pane_dead_status}/#{pane_dead_signal}) to tell adhoc a session ended, and `respawn-pane -k -t %N 'claude --resume <uuid>'` to resume in place, which keeps the pane id and options. Use #{hook_pane}/#{hook_window} in pane-exited and window-unlinked.
- Open UI overlays (palette, menus) from key bindings, or from Go with a non-blocking exec (or close them with display-popup -C). Never wait on a display-popup or display-menu process from the daemon loop.
- Adopt the outer-tmux harness for e2e tests: a fixed 200x50 outer pane running `env -u TMUX tmux -L <inner> attach`; inject keys with outer send-keys and assert on outer capture-pane. Re-attach after changing terminal-features or extended-keys. Poll state instead of sleeping, wait longer than escape-time after Escape, and enable extended-keys on the inner server before sending S-/C- modified Enter.
- For automated prompts into interactive claude: wait for the ready screen plus about 1s of quiet after startup, send text with `send-keys -l`, then Enter after a short gap. Prefer passing the first prompt as a CLI argument. Never send double Escape.
- Before relying on Shift+Enter on the WSL target, check in Windows Terminal (WSL) whether WT honours tmux's extended-keys request. Until then, document Alt+Enter as the reliable newline key inside adhoc.

FIXTURES:
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/adhoc.tmux.conf
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/list_panes_a.psv
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/list_windows_a.psv
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/list_clients.psv
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/control_mode_transcript.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/claude_title_subscription.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/hook_events.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/claude_screen_ready_200x50.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/claude_screen_in_slot_169x50.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/claude_screen_after_stream_swaps_169x50.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/outer_harness_view_claude_in_slot_200x50.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/outer_harness_view_menu.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/outer_harness_view_popup.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/fixtures/perf_tmux34.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_swap.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_join.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_chain.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_death.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_death3.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_keys.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_ui.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_opts.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_extkeys_run1.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_extkeys.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_extkeys_off.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_resize.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_resize2.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_crash.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_e2e.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_e2e_run1_noexec.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_claude_exit.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_ctl_probe.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_title_watch.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/evidence_perf.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/setup2.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/outer_setup.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/nav.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/resync.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/e2e_nav.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/crash_repro.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/crash_repro2.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/perf.py
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/ctl_probe.py
/home/user/.claude/jobs/1eda59e7/tmp/spike-tmux/title_watch.py

PAYLOADS:
### list-panes -a -F '#{pane_id}|#{window_id}|#{window_name}|#{@adhoc_sid}|#{pane_pid}|#{pane_current_command}|#{pane_title}|#{pane_dead}|#{pane_dead_status}|#{pane_width}x#{pane_height}|#{window_layout}'   (host redacted; %4 = dead claude)
%0|@0|main||1184283|bash|host|0||30x49|4747,200x49,0,0{30x49,0,0,0,169x49,31,0,1}
%1|@0|main||1184292|sleep|host|0||169x49|4747,200x49,0,0{30x49,0,0,0,169x49,31,0,1}
%2|@1|s1|s1|1184302|bash|host|0||169x49|d47f,169x49,0,0,2
%3|@2|s2|s2|1184319|bash|host|0||169x49|d480,169x49,0,0,3
%4|@3|s3|s3|1188570|claude||1|0|169x49|d481,169x49,0,0,4

### live claude pane (before /exit)
pid=1184338 cmd=claude title=✳ Claude Code alt=1     (history_size=0)
after /exit: dead=1 status=0 signal= alt=0 title= cmd=claude

### layout strings around a swap (main window, 200x50, no client attached)
before: fab5,200x50,0,0{30x50,0,0,0,169x50,31,0,1}
after swap-pane -d -s %2 -t %1: 7ab6,200x50,0,0{30x50,0,0,0,169x50,31,0,2}

### hook outputs
died %5 sid=sid-d1 status=3 signal= win=d1
died %6 sid=sid-d2 status= signal=15 win=d2
died hook_pane=%12 pane_id=%12 hook_window= status=4
exited hook_pane=%13 pane_id=%0 hook_window= hook_window_name=      <- pane_id WRONG, use hook_pane
window-unlinked hook_window=@16 window_id=@0                         <- window_id WRONG, use hook_window
died %4 s3 0                                                         <- real claude /exit

### control mode transcript (abridged)
%begin 1795877855 3341 0
%end 1795877855 3341 0
%session-changed $0 adhoc
>>> refresh-client -B 'titles:%*:#{pane_title}'
%begin 1795877856 3347 1
%end 1795877856 3347 1
%subscription-changed titles $0 @0 0 %0 : host
%subscription-changed titles $0 @3 3 %4 :
>>> swap-pane -d -s %2 -t %1
%begin 1795877857 3350 1
%end 1795877857 3350 1
%window-pane-changed @1 %1
%window-pane-changed @0 %2
%layout-change @1 d47e,169x49,0,0,1 d47e,169x49,0,0,1
%layout-change @0 c747,200x49,0,0{30x49,0,0,0,169x49,31,0,2} c747,200x49,0,0{30x49,0,0,0,169x49,31,0,2} *
>>> new-window -d -t adhoc -n probe 'bash'
%window-add @29
%subscription-changed titles $0 @29 4 %30 : ✳ working title
%subscription-changed opt $0 @29 4 %30 : working
%window-renamed @29 probe2
%unlinked-window-close @29
>>> bogus-command
%begin 1795877863 3383 1
parse error: unknown command: bogus-command
%error 1795877863 3383 1
%exit

### inner client seen through the harness
client /dev/pts/23 200x50 term=tmux-256color features=256,bpaste,ccolour,clipboard,hyperlinks,cstyle,extkeys,focus,mouse,overline,RGB,strikethrough,title,usstyle
control client: client-1187846 attached,focused,control-mode,ignore-size,no-output,UTF-8 80x

### extended-keys results (outer send-keys: 'abc' S-Enter 'def' into claude)
off:    ❯ abcS-Enterdef
on:     ❯ abc /   def
always: ❯ abc /   def
M-Enter with off: ❯ abc /   def

### crash repro (tmux 3.4)
set -g window-size manual ; new-window -d -t r -n x 'sleep 600'  -> "server exited unexpectedly", rc=1, server DEAD

### perf (ms)
{"new_window_ms":{"p50":3.14,"p95":5.52},"cli_swap_pane_ms":{"p50":2.24,"p95":2.79,"max":3.13},"cli_chain_swap_ms":{"p50":2.38,"p95":5.08,"max":11.42},"cli_list_panes_a_ms":{"p50":2.04,"p95":2.27},"list_panes_bytes":1522,"ctl_swap_pane_ms":{"p50":0.84,"p95":0.98},"ctl_list_panes_a_ms":{"p50":0.35,"p95":0.38},"ctl_client_changed_window_sizes":false,"total_panes":30}

### harness view: claude in slot (outer capture, 200x50, abridged)
user@host:~/.claude/jobs/│
user@host:~/.claude/jobs/│ ▐▛███▛█   Claude Code v2.1.332
1eda59e7/tmp/spike-tmux$ │▝▜██████▀  Haiku 5.5 · Claude Ultra
                         │❯ Try "edit <filepath> to…"
                         │  ⏵⏵ bypass permissions on (shift+tab to cycle)
[adhoc] 0:main* 1:s1  2:s2  3:s3                                         23:56
```
