# Spike: plugin

(Recorded 2026-11-28 on native Ubuntu 24.04, tmux 3.4, Claude Code 2.1.332.)

```text
SUMMARY:
I loaded a plugin with `--plugin-dir` (adhoc-spike: a hook on 32 events, agents/researcher.md, agents/reviewer.md, skills/orchestrate, commands/ping.md) into interactive Claude Code 2.1.332 (`--model haiku`) on a private tmux socket (`-L spike-plugin`) started with a clean environment. All six checks were run and saved as fixtures.

1. **`--append-system-prompt`**: works. Every reply ended with ZEBRA. After `--resume` without the flag, ZEBRA still appeared. That fits the docs' system-prompt snapshot rule, but it could also be the model copying the earlier replies.
2. **Hooks add up**: `--plugin-dir` adds to the installed plugins' hooks rather than replacing them. The debug log shows superpowers' SessionStart and security-guidance's hooks still running. In one run, a Stop hook from inline `--settings`, one from project settings.local.json and one from the plugin all fired. The `CLAUDE_CODE_PLUGIN_DIRS` env var loads the plugin the same way `--plugin-dir` does.
3. **Plugin subagents**: `agent_type` is namespaced, e.g. `adhoc-spike:researcher`. In an interactive session they start in the background: PostToolUse(Agent) returns `status:"async_launched"`. Each finished agent sends a new UserPromptSubmit whose `prompt` starts with `<\task-notification>`. Claude Code's own internal agents fire SubagentStop with `agent_type:""` after Stop.
4. **Permission flow**: PermissionRequest fires right away. Notification(`permission_prompt`) follows 6.0 s later. No hook fires when the user approves; the next event is PostToolUse. Denying with Esc fires nothing at all: no Stop, no failure event, and no idle_prompt even after about 85 s.
5. **Idle and exit**: Notification(`idle_prompt`) fired 60.05 s after Stop. SessionEnd reason is `prompt_input_exit` for /exit, `other` for SIGHUP and `clear` for /clear. /clear also starts a new session_id in the same process, so the UUID given with `--session-id` stops being the live conversation.
6. **Hook timing**: hooks are synchronous. Test sleeps of 3 s on UserPromptSubmit, 2 s on PreToolUse and 3 s on Stop each delayed the turn by that much, with a "running … hooks" spinner. `"async": true` (command hooks) runs in the background ("moved to the background (2ms)") and did not delay the reply. The bash+jq logger took about 50 ms per call, and 170–340 ms on SessionStart at startup.

**Mistake on my side, now reverted**: typing `/model sonnet` and then `/model haiku` in a spike session saved the model as the default in your `~/.claude/settings.json`. I set `"model"` back to `"opus"`. That value comes from an earlier copy of the file in a sibling agent's transcript, and the file is back to its original size (1028 bytes). Please check that key. No other part of the user settings was changed.

The tmux server is stopped, its leftover socket file is removed, and none of the 5 claude processes I started is still running.

RECIPES:
## Start a private tmux server with a clean environment so the Claude-daemon variables (CLAUDECODE, CLAUDE_CODE_SESSION_ID, messaging socket/token, etc.) do not leak into the nested claude
env -i HOME="$HOME" USER="$USER" LOGNAME="$USER" PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin" SHELL=/bin/bash TERM=xterm-256color COLORTERM=truecolor LANG=en_US.UTF-8 XDG_RUNTIME_DIR=/run/user/$(id -u) \
  tmux -L spike-plugin -f /dev/null new-session -d -s spk -x 200 -y 50 -c <proj> "bash --noprofile --norc"
# script: /home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/start-tmux.sh
## Launch interactive claude with the plugin, a fixed session id, an appended system prompt, a custom env tag and a debug log; accept trust; send a prompt
SID=$(cat /proc/sys/kernel/random/uuid)
tmux -L spike-plugin send-keys -t spk -l "ADHOC_SID=spike-main claude --model haiku --session-id $SID --plugin-dir $PWD/adhoc-spike --append-system-prompt 'Always end every reply with the token ZEBRA.' --debug-file $PWD/raw/debug-main.log"; tmux -L spike-plugin send-keys -t spk Enter
# trust dialog: default is '❯ No, exit' -> Down, Enter
tmux -L spike-plugin send-keys -t spk Down; sleep 0.3; tmux -L spike-plugin send-keys -t spk Enter
tmux -L spike-plugin send-keys -t spk -l 'Say hi.'; tmux -L spike-plugin send-keys -t spk Enter
# switch bypass -> manual(default): BTab twice (bypass->auto->manual)
tmux -L spike-plugin send-keys -t spk BTab; tmux -L spike-plugin send-keys -t spk BTab
## Plugin layout and a hooks.json in exec form (no shell quoting; ${CLAUDE_PLUGIN_ROOT} may be used in command/args)
adhoc-spike/
  .claude-plugin/plugin.json   {"name":"adhoc-spike","version":"0.0.1","description":"..."}
  hooks/hooks.json             {"description":"...","hooks":{"Stop":[{"hooks":[{"type":"command","command":"/abs/log-hook.sh","args":["Stop"],"timeout":10}]}], "FileChanged":[{"matcher":"watched.txt","hooks":[...]}], ...}}
  agents/researcher.md         ---\nname: researcher\ndescription: ...\nmodel: haiku\ntools: Read, Grep, Glob\ncolor: cyan\n---\n<role prompt>
  skills/orchestrate/SKILL.md  ---\nname: orchestrate\ndescription: ...\n---\n<steps>
  commands/ping.md             ---\ndescription: ...\n---\n<prompt>
# generator: /home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/gen-hooks.sh ; validate: claude plugin validate <dir>
## Hook logger that appends one JSON line per event safely under concurrency (flock) and records env and parent PID
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/log-hook.sh <EventName>
# core: input=$(cat); line=$(jq -c -n --arg ev "$ev" --arg raw "$input" '{event:$ev, ts:now, stdin:(try ($raw|fromjson) catch $raw), env:{TMUX_PANE:env.TMUX_PANE, CLAUDE_CODE_SESSION_ID:env.CLAUDE_CODE_SESSION_ID, CLAUDE_PID:env.CLAUDE_PID, ...}}'); ( flock 9; printf '%s\n' "$line" >&9 ) 9>>events.jsonl; exit 0
# delay switch for overhead tests: echo 3 > sleep.<EventName>
## Add hooks without touching settings files: inline --settings JSON (merges with plugin and project hooks), async variant
claude --model haiku --resume "$SID" --plugin-dir <dir> --settings '{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/abs/log-hook.sh","args":["SettingsStop"]}]}],"UserPromptSubmit":[{"hooks":[{"type":"command","command":"/abs/log-hook.sh","args":["AsyncUPS"],"async":true}]}]}}'
# script: run2.sh
## Load the plugin through an env var instead of a flag (e.g. set once in the tmux global environment)
CLAUDE_CODE_PLUGIN_DIRS=/abs/adhoc-spike claude --model haiku ...   # requires >= 2.1.280; absolute paths; project/local settings cannot set it
## Check which hooks ran and how long each took (including other plugins' hooks)
claude ... --debug-file /path/debug.log
grep -E 'Hooks: [A-Za-z]+.*finished with status|moved to the background|Registered [0-9]+ hooks' /path/debug.log
## Wait for an event or screen state without long sleeps
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/waitev.sh Stop 2 90   # waits until events.jsonl has >=2 Stop lines
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/waitfor.sh spk 'bypass|manual mode' 30

GOTCHAS:
- INCIDENT (fixed, please check): typing '/model sonnet' then '/model haiku' in a spike session saved the model to the user's ~/.claude/settings.json ('saved as your default for new sessions'). I set "model" back to "opus" from an earlier copy of the file found in a sibling agent's transcript; the file is back to its original size (1028 bytes). adhoc must never send /model to a session; use --model at launch.
- Esc on a permission prompt (deny or interrupt) fires NO hook: no Stop, no PostToolUseFailure, no PermissionDenied, and no idle_prompt afterwards. A status built only on hooks stays stuck at 'needs-input'. A fallback is required: read the transcript JSONL for '[Request interrupted by user for tool use]' or the screen for 'Interrupted · What should Claude do instead?'.
- No hook fires when the user approves a permission prompt. Treat the next PostToolUse, PostToolUseFailure or Stop for that session as the end of 'needs-input'.
- /clear switches to a NEW session_id in the same process (SessionEnd reason=clear, then SessionStart source=clear with a new id). The UUID given with --session-id is then stale; re-key adhoc's session on SessionStart(source=clear) using TMUX_PANE or an ADHOC_* env var, which both survive /clear.
- Subagents start in the background by default in interactive mode (fork mode). Stop can fire while they still run, and each finished agent starts a new turn on its own: UserPromptSubmit with a prompt starting '<\task-notification>'. Stop is not 'done'; check Stop.background_tasks and expect more turns.
- Claude Code's internal agents (prompt suggestions, the /compact summarizer) fire SubagentStop with agent_type '' about 1–2 s after Stop, with no SubagentStart. Ignore them or status flips back to 'working'.
- No hook fires before workspace trust is accepted, and the trust dialog defaults to '❯ No, exit'. Detect it on screen ('Quick safety check: Is this a project you created or one you trust?') or pre-trust the folders.
- Hooks are synchronous by default. A slow UserPromptSubmit, PreToolUse or Stop hook delays the model call, tool or end of turn by its full run time and shows a 'running … hooks' spinner. Status hooks must return in milliseconds or use "async": true.
- MessageDisplay holds each rendered batch until the hook returns (our logger took 67 ms on average). Do not register MessageDisplay in the adhoc plugin.
- WorktreeCreate was left out on purpose. A WorktreeCreate hook replaces git worktree creation entirely and must print the worktree path; a logger that prints nothing would break --worktree and isolation:worktree. Never register it in a generic status plugin.
- Hook processes for one turn finish in parallel and out of order (SubagentStart vs PostToolUse(Agent); MessageDisplay vs Stop). Order events by their own fields and the hook's spawn time, not by arrival.
- SessionEnd hooks share a 1.5 s total budget, and timeouts set on plugin hooks do not raise it. Keep SessionEnd work to one write.
- The user's settings set defaultMode=bypassPermissions, so every new or resumed session starts in bypass and a resume does not keep the last mode. Pass --permission-mode explicitly. shift+tab from bypass goes to auto, which switched the model to sonnet (PostModelSwitch source:auto).
- If the tmux server for nested claude sessions is started from inside a Claude Code session, it inherits CLAUDECODE, CLAUDE_CODE_SESSION_ID, CLAUDE_CODE_MESSAGING_SOCKET/TOKEN, CLAUDE_PID and more. Start the adhoc tmux server with a scrubbed environment (env -i ...).
- Claude Code prints 'tmux focus-events off · add set -g focus-events on' under tmux. Notification timing (permission_prompt, idle_prompt) depends on whether the user looks away from the terminal, so the adhoc tmux config should set focus-events on.
- The plugin name and its agent and skill names are namespaced: subagent_type and agent_type are 'adhoc-spike:researcher', and the skill command is /adhoc-spike:orchestrate. SubagentStart matchers need anchors (^adhoc-spike:researcher$) because the colon puts them on the regex path.
- Plugin agent frontmatter ignores permissionMode, hooks, mcpServers and initialPrompt. Put role hooks in the plugin's hooks.json and filter on agent_type.
- TaskCreate and TaskUpdate tools were not available in this interactive session, so TaskCreated and TaskCompleted never fire there. FileChanged did not fire for a registered plugin matcher in two attempts (inferred unreliable or unsupported from plugins). CwdChanged did not fire because Claude Code reset 'cd /tmp' to the project dir.
- /tmp/tmux-1000/<sock> stays behind after kill-server when the server died on its own; remove the stale socket file.

RECS:
- Status state machine for adhoc, keyed by TMUX_PANE plus an ADHOC_SID env var set at launch (both reach every hook and survive /clear). Map UserPromptSubmit, PreToolUse and PostToolUse to working (a prompt starting '<\task-notification>' is an automatic turn, still working). PermissionRequest maps to needs-input (immediate; Notification permission_prompt is only a 6 s-delayed duplicate). Stop maps to idle/done when background_tasks is empty, otherwise to 'waiting-bg'. StopFailure maps to error(error). Notification idle_prompt marks idle for 60 s. SessionEnd maps to exited(reason). Ignore SubagentStop with agent_type == ''.
- Add a fallback for the gaps hooks leave: after PermissionRequest, if no PostToolUse, PostToolUseFailure or Stop arrives, read the last lines of transcript_path (known from any earlier hook) for '[Request interrupted by user for tool use]', or match the screen for 'Interrupted · What should Claude do instead?'. Use the trust-dialog screen pattern before SessionStart.
- Write the hook handler as a tiny static Go binary (adhoc hook <Event>) in exec form ('command': '${CLAUDE_PLUGIN_ROOT}/bin/adhoc-hook', 'args': ['Stop']). It should read stdin, write one datagram or line to a Unix socket or append-only file under $XDG_RUNTIME_DIR/adhoc, and exit 0 in under 5 ms. The bash+jq version measured about 50 ms per call. Set "async": true on events where no decision is needed (Stop, PostToolUse, SubagentStop, Notification, SessionStart) so the UI is never delayed, and keep synchronous hooks only where adhoc must inject context.
- Register only the events adhoc needs: SessionStart, UserPromptSubmit, PreToolUse, PermissionRequest, PostToolUse, PostToolUseFailure, PostToolBatch (optional), Notification, SubagentStart, SubagentStop, Stop, StopFailure, PreCompact, PostCompact, SessionEnd, plus optionally PostModelSwitch and InstructionsLoaded. Never register MessageDisplay or WorktreeCreate/WorktreeRemove.
- Use CLAUDE_CODE_PLUGIN_DIRS=<adhoc plugin dir> in the adhoc tmux server's global environment instead of adding --plugin-dir to every launch. It worked identically and composes with the user's installed plugins, settings hooks and project hooks; nothing is replaced.
- For automatic orchestration (the user's ultra-code substitute), ship role agents (planner, researcher, implementer, reviewer, tester; model and tools set in frontmatter) plus an 'orchestrate' skill in the adhoc plugin. Add an --append-system-prompt (or --append-system-prompt-file) launch rule such as 'For multi-step tasks, use the adhoc-plugin:orchestrate skill and launch independent Agent calls in one message'. This spike showed parallel launch of plugin agents from one prompt, background execution and automatic result turns. Track the team in the sidebar from SubagentStart/SubagentStop (agent_id, agent_type, agent_transcript_path, last_assistant_message).
- Treat --append-system-prompt as fixed per conversation: it is recorded on the first request and reused on --resume until compaction. Change orchestration rules for running sessions with a SessionStart or UserPromptSubmit hook that returns additionalContext, or with --system-prompt-snapshot off.
- Always launch sessions with an explicit --model, --permission-mode and --session-id, and on reboot use --resume <id>. Never send /model, and avoid letting users cycle into auto mode by accident, since it switches the model to sonnet. Pass --name for a readable title; SessionStart.session_title echoes it.
- Start the adhoc tmux server with a scrubbed environment and its own config (-f adhoc.conf, set -g focus-events on), and record CLAUDE_PID from the first hook to map pane to claude PID to session_id. The hook's PPID equals CLAUDE_PID in exec form.

FIXTURES:
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/fixtures/events.redacted.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/fixtures/hook-stdin.redacted.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/fixtures/timeline.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/fixtures/payload-samples.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/fixtures/samples/
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/fixtures/screens/
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/fixtures/adhoc-spike-plugin/
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/fixtures/log-hook.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/events.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/adhoc-spike/
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/log-hook.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/gen-hooks.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/start-tmux.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/run2.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/run3.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/run4.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/run5.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/make-fixtures.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/raw/
/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/docs/

PAYLOADS:
### Hook stdin per event (redacted; transcript_path/scratchpad_dir/cwd removed; full versions in fixtures/samples/*.json)
## SessionStart (startup)
{"session_id":"ea050552-a61d-40d3-830d-6599e362d226","hook_event_name":"SessionStart","source":"startup","model":"claude-haiku-5-5"}
## SessionStart (resume)
{"session_id":"ea050552-a61d-40d3-830d-6599e362d226","hook_event_name":"SessionStart","source":"resume","seconds_since_last_response":33,"context_tokens":55264,"prompt_cache_likely_expired":false,"estimated_cache_write_usd":0.0111}
## SessionStart (clear) -- NEW session_id
{"session_id":"1097973f-8dfe-4e1c-b9e0-9edc5fea6422","hook_event_name":"SessionStart","source":"clear"}
## SessionStart (compact)
{"session_id":"5ef2b756-4fd5-46ca-ad91-49847420c359","prompt_id":"23b7bc68-...","hook_event_name":"SessionStart","source":"compact","model":"claude-haiku-5-5"}
## InstructionsLoaded
{"session_id":"5ef2b756-...","hook_event_name":"InstructionsLoaded","file_path":"/home/user/.../proj/CLAUDE.md","memory_type":"Project","load_reason":"session_start"}
## UserPromptSubmit
{"session_id":"ea050552-...","prompt_id":"901f0240-8dbb-47b2-bea6-245edac1ca12","permission_mode":"bypassPermissions","hook_event_name":"UserPromptSubmit","prompt":"Say hi."}
## UserPromptSubmit (turn started on its own by a background agent finishing)
{"session_id":"ea050552-...","prompt_id":"8256165e-...","permission_mode":"bypassPermissions","hook_event_name":"UserPromptSubmit","prompt":"<\task-notification>\n<task-id>a6417e544a5827c9f</task-id>\n<tool-use-id>toolu_01CG...</tool-use-id>\n<output-file>/tmp/claude-UID/<proj>/<sid>/tasks/a6417e544a5827c9f.output</output-file>\n<status>completed</status>\n<summary>Agent \"Answer 2+2 (researcher)\" finished</summary>\n<note>...</note>\n<result>[researcher] 2+2 = 4.</result>\n<usage><subagent_tokens>3922</subagent_tokens><tool_uses>0</tool_uses><duration_ms>1083</duration_ms></usage>\n<\/task-notification>"}
## UserPromptExpansion
{"session_id":"ea050552-...","prompt_id":"2fd05852-...","permission_mode":"default","hook_event_name":"UserPromptExpansion","expansion_type":"slash_command","command_name":"adhoc-spike:ping","command_args":"","command_source":"plugin","prompt":"/adhoc-spike:ping"}
## PreToolUse (Agent)
{"session_id":"ea050552-...","prompt_id":"e304fbd9-...","permission_mode":"bypassPermissions","effort":{"level":"medium"},"hook_event_name":"PreToolUse","tool_name":"Agent","tool_input":{"description":"Answer 2+2 (researcher)","prompt":"What is 2+2? Answer concisely with the result.","subagent_type":"adhoc-spike:researcher"},"tool_use_id":"toolu_01CGvP6N9Z2CR8tbcL4AD6H5"}
## PreToolUse (Bash)
{"...":"common","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"touch x.txt && ls -l x.txt","description":"Create empty file x.txt and confirm it exists"},"tool_use_id":"toolu_019E9JHzHihbJmt389Hjfisd"}
## PermissionRequest (no tool_use_id)
{"session_id":"ea050552-...","prompt_id":"73c96b7e-...","permission_mode":"default","effort":{"level":"medium"},"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"touch x.txt && ls -l x.txt","description":"Create empty file x.txt and confirm it exists"},"permission_suggestions":[{"type":"addDirectories","directories":["/home/user/.../proj"],"destination":"session"},{"type":"setMode","mode":"acceptEdits","destination":"session"}]}
## Notification (permission_prompt, +6.0 s after PermissionRequest)
{"session_id":"ea050552-...","prompt_id":"73c96b7e-...","hook_event_name":"Notification","message":"Claude needs your permission","notification_type":"permission_prompt"}
## Notification (idle_prompt, +60.05 s after Stop)
{"session_id":"ea050552-...","prompt_id":"73c96b7e-...","hook_event_name":"Notification","message":"Claude is waiting for your input","notification_type":"idle_prompt"}
## PostToolUse (Bash)
{"...":"common","hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"touch x.txt && ls -l x.txt","description":"..."},"tool_response":{"stdout":"-rw-rw-r-- 1 user user 0 Nov 28 23:37 x.txt","stderr":"","interrupted":false,"isImage":false,"noOutputExpected":false},"tool_use_id":"toolu_019E9JHzHihbJmt389Hjfisd","duration_ms":56}
## PostToolUse (Agent, background launch)
{"...":"common","hook_event_name":"PostToolUse","tool_name":"Agent","tool_input":{"description":"Answer 2+2 (researcher)","prompt":"...","subagent_type":"adhoc-spike:researcher"},"tool_response":{"isAsync":true,"status":"async_launched","agentId":"a6417e544a5827c9f","description":"Answer 2+2 (researcher)","resolvedModel":"claude-haiku-5-5","prompt":"...","outputFile":"/tmp/claude-UID/<proj>/<sid>/tasks/a6417e544a5827c9f.output","canReadOutputFile":true,"canContinueAgent":true},"tool_use_id":"toolu_01CGvP6N9Z2CR8tbcL4AD6H5","duration_ms":15}
## PostToolUseFailure
{"...":"common","hook_event_name":"PostToolUseFailure","tool_name":"Bash","tool_input":{"command":"cat /nonexistent/file","description":"Attempt to read a nonexistent file"},"tool_use_id":"toolu_01QXm7AnuuTg1EBkG4Mpf8qs","error":"Exit code 1\ncat: /nonexistent/file: No such file or directory","is_interrupt":false,"duration_ms":28}
## PostToolBatch
{"...":"common","hook_event_name":"PostToolBatch","tool_calls":[{"tool_name":"Agent","tool_input":{"description":"Answer 2+2 (researcher)","subagent_type":"adhoc-spike:researcher","prompt":"..."},"tool_use_id":"toolu_01CG...","tool_response":"[{\"type\":\"text\",\"text\":\"Async agent launched successfully. ...\"}]"},{"tool_name":"Agent","...":"reviewer"}]}
## SubagentStart (minimal)
{"session_id":"ea050552-...","prompt_id":"e304fbd9-...","agent_id":"a6417e544a5827c9f","agent_type":"adhoc-spike:researcher","hook_event_name":"SubagentStart"}
## SubagentStop
{"session_id":"ea050552-...","prompt_id":"e304fbd9-...","permission_mode":"bypassPermissions","agent_id":"a6417e544a5827c9f","agent_type":"adhoc-spike:researcher","effort":{"level":"medium"},"hook_event_name":"SubagentStop","stop_hook_active":false,"agent_transcript_path":"/home/user/.claude/projects/<proj>/<sid>/subagents/agent-a6417e544a5827c9f.jsonl","last_assistant_message":"[researcher] 2+2 = 4.","background_tasks":[{"id":"a6417e544a5827c9f","type":"subagent","status":"running","description":"Answer 2+2 (researcher)","agent_type":"adhoc-spike:researcher"},{"id":"a6f7810634f196d0f","type":"subagent","status":"running","description":"Answer 2+2 (reviewer)","agent_type":"adhoc-spike:reviewer"}],"session_crons":[]}
## SubagentStop (Claude Code's own internal agent -- IGNORE for status)
{"...":"common","agent_id":"a99016a7964420baa","agent_type":"","hook_event_name":"SubagentStop","stop_hook_active":false,"agent_transcript_path":".../subagents/agent-a99016a7964420baa.jsonl","last_assistant_message":"show me the subagent results\nZEBRA","background_tasks":[],"session_crons":[]}
## MessageDisplay
{"session_id":"ea050552-...","prompt_id":"901f0240-...","hook_event_name":"MessageDisplay","turn_id":"fe07dd03-d4c7-4571-b63b-2dde6ead82f0","message_id":"41b53165-cf53-4b12-abfc-ec79b7bd9dd7","index":0,"final":false,"delta":"Hi! What can I help you with today?\n\n"}
## Stop
{"session_id":"ea050552-...","prompt_id":"901f0240-...","permission_mode":"bypassPermissions","effort":{"level":"medium"},"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"Hi! What can I help you with today?\n\nZEBRA","background_tasks":[],"session_crons":[]}
## StopFailure
{"session_id":"1735f2db-6f04-4aa3-a890-9d3b4f1626f5","prompt_id":"3f56dd57-...","effort":{"level":"high"},"hook_event_name":"StopFailure","error":"model_not_found","last_assistant_message":"There's an issue with the selected model (claude-nonexistent-9-9). It may not exist or you may not have access to it. Run /model to pick a different model."}
## PreCompact / PostCompact
{"session_id":"5ef2b756-...","prompt_id":"23b7bc68-...","hook_event_name":"PreCompact","trigger":"manual","custom_instructions":null}
{"session_id":"5ef2b756-...","prompt_id":"23b7bc68-...","hook_event_name":"PostCompact","trigger":"manual","compact_summary":"<analysis>\nChronological walk-through ...<trimmed>"}
## PreModelSwitch / PostModelSwitch
{"session_id":"5ef2b756-...","hook_event_name":"PreModelSwitch","from_model":"claude-haiku-5-5","to_model":"claude-sonnet-5-5","requested_model":"sonnet","source":"command","context_tokens":56943,"prompt_cache_warm":true,"cache_ttl":"1h","estimated_cache_write_usd":0.2278,"pricing":"catalog"}
{"session_id":"ea050552-...","hook_event_name":"PostModelSwitch","from_model":"claude-haiku-5-5","to_model":"claude-sonnet-5-5","requested_model":null,"source":"auto","context_tokens":54162,"prompt_cache_warm":true,"cache_ttl":"1h","estimated_cache_write_usd":0.2166,"pricing":"catalog"}
## ConfigChange
{"session_id":"5ef2b756-...","hook_event_name":"ConfigChange","source":"local_settings","file_path":"/home/user/.../proj/.claude/settings.local.json"}
## SessionEnd
{"session_id":"ea050552-...","prompt_id":"0a3478c3-...","hook_event_name":"SessionEnd","reason":"prompt_input_exit"}   # /exit
{"session_id":"ea050552-...","prompt_id":"494f233f-...","hook_event_name":"SessionEnd","reason":"other"}               # SIGHUP to claude pid
{"session_id":"5ef2b756-...","prompt_id":"44b6c953-...","hook_event_name":"SessionEnd","reason":"clear"}               # /clear

### Logger line envelope (fixtures/events.redacted.jsonl)
{"event":"SessionStart","ts":1795876578.155,"te":1795876578.195,"stdin":{...},"proc":{"pid":"1067082","ppid":"1066332","pcomm":"claude","gpid":"1066043","gcomm":"bash","stdin_tty":"no"},"env":{"CLAUDE_PROJECT_DIR":"/home/user/.../proj","CLAUDE_PLUGIN_ROOT":"/home/user/.../adhoc-spike","CLAUDE_PLUGIN_DATA":"/home/user/.claude/plugins/data/adhoc-spike-inline","CLAUDE_SESSION_ID":null,"CLAUDE_CODE_SESSION_ID":"ea050552-...","CLAUDE_EFFORT":null,"CLAUDE_CODE_ENTRYPOINT":"cli","CLAUDECODE":"1","CLAUDE_PID":"1066332","ADHOC_SID":"spike-main","TMUX_PANE":"%0","TMUX":"/tmp/tmux-1000/spike-plugin,1066042,0","PWD":"/home/user/.../proj","claude_like_names":["CLAUDECODE","CLAUDE_CODE_CHILD_NOTES_DIR","CLAUDE_CODE_CHILD_SESSION","CLAUDE_CODE_ENTRYPOINT","CLAUDE_CODE_MESSAGING_SOCKET","<redacted-name>","CLAUDE_CODE_SESSION_ATTENDED","CLAUDE_CODE_SESSION_ID","CLAUDE_ENV_FILE","CLAUDE_PID","CLAUDE_PLUGIN_DATA","CLAUDE_PLUGIN_ROOT","CLAUDE_PROJECT_DIR"]}}

### Event order: two parallel plugin subagents (test b)
UserPromptSubmit -> PreToolUse(Agent researcher) -> SubagentStart(adhoc-spike:researcher) -> PostToolUse(Agent, async_launched) -> PreToolUse(Agent reviewer) -> SubagentStart(adhoc-spike:reviewer) -> PostToolUse(Agent) -> PostToolBatch -> SubagentStop(researcher, bg=2) -> SubagentStop(reviewer, bg=1) -> MessageDisplay.. -> Stop -> UserPromptSubmit(<\task-notification> researcher) -> UserPromptSubmit(<\task-notification> reviewer) -> MessageDisplay.. -> Stop -> SubagentStop(agent_type "") x2

### Event order: permission approve vs Esc-deny
approve: UserPromptSubmit -> PreToolUse(Bash) -> PermissionRequest -> [+6.0s] Notification(permission_prompt) -> [user Enter] -> PostToolUse -> PostToolBatch -> MessageDisplay -> Stop -> SubagentStop("") -> [+60s] Notification(idle_prompt)
Esc-deny: UserPromptSubmit -> PreToolUse(Bash) -> PermissionRequest -> [Esc] -> (nothing; transcript gets "[Request interrupted by user for tool use]")
```
