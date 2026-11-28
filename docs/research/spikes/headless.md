# Spike: headless

(Recorded 2026-11-28 on native Ubuntu 24.04, tmux 3.4, Claude Code 2.1.332.)

```text
SUMMARY:
I tested headless `claude -p` (Claude Code 2.1.332, `--model haiku`, roughly $0.15 in total) as a worker for an external orchestration engine. I also simulated an in-house LLM gateway by running a local logging reverse proxy as ANTHROPIC_BASE_URL. Main results:

(1) `--json-schema` puts the object in the top-level result field `structured_output`. `result` holds the same object as a JSON string. Claude Code implements it as a synthetic `StructuredOutput` tool (stop_reason "tool_use", one extra turn). It still works with CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1, so it is safe behind a gateway.

(2) The stream-json event order is: system/hook_* (SessionStart), system/init, system/status, system/thinking_tokens, stream_event (only with partial messages), assistant, user, rate_limit_event, system/task_* (subagents), result.

(3) The subagent tool_use is named "Agent" (the init `tools` list still says "Task"). Its input keys are {subagent_type, description, prompt, run_in_background}. Subagent messages carry parent_tool_use_id (the Agent tool_use id) plus agent_id, subagent_type and task_description. `--forward-subagent-text` adds the subagent's own assistant messages. In this version a subagent runs in the background when run_in_background is unset. The stream then has 2 result events (result_index 0 and 1) and the process waits for the subagent. CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1 forces foreground.

(4) 4 concurrent workers with the user's full plugin and MCP setup: about 5.0 s wall, 4.6 s user CPU and 270 MB max RSS each, $0.0041 per "reply OK". With lean flags (`--setting-sources project,local --strict-mcp-config`): about 2.4 s, 0.85 s CPU, about 245 MB, $0.00105. 8 lean workers in parallel finished in 2.6 s total.

(5) `--resume <id>` keeps the same session_id and works from another cwd. `--fork-session` creates a new id. Reusing a `--session-id` fails with exit 1.

(6) In -p, anything that needs approval is denied automatically. The denial shows up as an is_error tool_result plus `permission_denials[]`, and the process still exits 0. `--allowedTools`, acceptEdits and dontAsk with an allow rule all allow `touch` outside ~/.claude. Inside ~/.claude everything is treated as a "sensitive file", so only bypassPermissions and auto mode work there.

(7) Docs plus the gateway simulation: subagents, hooks, plugins, skills, MCP, CLAUDE.md and Workflows are listed as available on every provider. Through the simulated gateway, plugin agents, hooks and even the Workflow tool worked in -p. These need a claude.ai account: Remote Control (also turned off whenever ANTHROPIC_BASE_URL is a non-Anthropic host), cloud sessions, /schedule, ultrareview, Code Review, Chrome, voice and claude.ai MCP connectors. Ultracode needs Workflows enabled and a model that Claude Code knows supports xhigh effort. Behind the gateway, x-claude-code-session-id equals session_id and x-claude-code-agent-id equals the subagent task_id, which allows per-agent cost attribution.

(8) A recommended worker command line is under recipes.

RECIPES:
## Planner call: structured task split (read .structured_output)
cd <project> && claude -p --model haiku --output-format json \
  --json-schema '{"type":"object","properties":{"tasks":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string"},"role":{"type":"string"},"goal":{"type":"string"}},"required":["id","role","goal"]}}},"required":["tasks"]}' \
  -- "Split 'add a /health endpoint to a Go web server' into 3 tasks with roles implementer, tester, reviewer." < /dev/null \
  | jq '{ok:(.is_error|not), session_id, cost:.total_cost_usd, tasks:.structured_output.tasks}'
## Recommended non-interactive worker command line for the adhoc engine (one turn, streaming, final result guaranteed)
CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1 \
claude -p \
  --model <alias-or-gateway-id> \
  --output-format stream-json --verbose --include-hook-events [--forward-subagent-text] \
  --session-id <uuid-we-generate>          # follow-ups: --resume <uuid> instead
  --plugin-dir ~/.local/share/adhoc/plugin  # role agents (adhoc:<role>), hooks, skills; NEVER with --safe-mode/--bare
  --strict-mcp-config [--mcp-config <adhoc-mcp.json>] \
  [--setting-sources project,local --settings <adhoc-worker-settings.json>]  # lean mode; settings JSON must re-carry gateway env + permissions
  --permission-mode acceptEdits --permission-prompts none \
  --allowedTools "Bash(git *)" "Bash(go *)" "Bash(make *)" \
  --max-budget-usd 2 \
  --append-system-prompt "<role contract: report format, scope>" \
  -- "<task prompt>" < /dev/null
# parse: last line type==result (highest result_index); success = exit 0 && is_error==false; surface permission_denials[]; per-agent progress from system/task_started|task_progress|task_notification
## Persistent multi-turn worker over stdin (avoid ~1-2.5 s respawn per turn)
mkfifo w.fifo
claude -p --model haiku --input-format stream-json --output-format stream-json --verbose < w.fifo > w.out.jsonl &
exec 3> w.fifo
printf '%s\n' '{"type":"user","message":{"role":"user","content":"Remember the number 7. Reply OK."}}' >&3
# wait until a {"type":"result"} line appears, then send the next turn
printf '%s\n' '{"type":"user","message":{"role":"user","content":"What number? Digits only."}}' >&3
exec 3>&-   # EOF -> claude exits 0
# NOTE: result.total_cost_usd is cumulative; per-turn = model_usage_since_last_result
## Continue / fork a headless session
claude -p --model haiku --output-format json --resume 451a9f55-1c58-4268-96af-8be37a3eac00 -- "Now name the first task id only" < /dev/null   # same session_id
claude -p --model haiku --output-format json --resume <id> --fork-session -- "..." < /dev/null                                 # new session_id
## Inline subagent definition + observe Agent tool and subagent text
claude -p --model haiku --output-format stream-json --verbose --forward-subagent-text \
  --agents '{"tester":{"description":"Tests things","prompt":"You test things. Be brief."}}' \
  -- "Use the tester subagent to answer: is 3 prime? Then reply with its answer." < /dev/null \
  | jq -c 'select(.type=="assistant") | {p:.parent_tool_use_id, a:.agent_id, c:[.message.content[]|.type+":"+(.name//.text//"")]}'
## Permission matrix test harness (run OUTSIDE ~/.claude)
PERM_BASE=/tmp/x bash /home/user/.claude/jobs/1eda59e7/tmp/spike-headless/bin/perm.sh NAME --permission-mode default --allowedTools "Bash(touch *)"
# prints exit, z.txt existence, {result, permission_denials}
## Simulate an LLM gateway locally to inspect headers/body fields Claude Code sends (no secrets logged)
python3 -I /home/user/.claude/jobs/1eda59e7/tmp/spike-headless/bin/logproxy.py 18777 /tmp/proxy.log &
ANTHROPIC_BASE_URL=http://127.0.0.1:18777 claude -p --model haiku --output-format json -- "reply OK" < /dev/null
jq -c '{path,status,sid:.headers["x-claude-code-session-id"],agent:.headers["x-claude-code-agent-id"],beta:.headers["anthropic-beta"]}' /tmp/proxy.log
# add CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1 to see the gateway-safe beta set
## Concurrency/resource measurement
bash /home/user/.claude/jobs/1eda59e7/tmp/spike-headless/bin/parallel4.sh 8 /tmp/out "--setting-sources project,local --strict-mcp-config"   # /usr/bin/time -v per worker + result timings
## Engine health check / gateway doctor
claude -p --model "$MODEL" --output-format json --no-session-persistence --strict-mcp-config -- "reply OK" < /dev/null; echo exit=$?
# classify: exit!=0 && api_error_status==401 -> credential/header mismatch (switch ANTHROPIC_AUTH_TOKEN<->ANTHROPIC_API_KEY); 404 -> model id unknown (set ANTHROPIC_DEFAULT_*_MODEL); 400 'Extra inputs' -> CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1; subtype error_max_budget_usd -> budget

GOTCHAS:
- Do not judge success by `subtype`. An unknown model or a 401 returns subtype "success" with is_error=true and exit code 1. Use exit code, is_error, terminal_reason (completed|api_error|budget_exhausted) and api_error_status together.
- When a background subagent runs (the default when the model omits run_in_background), one -p run produces 2+ result events (result_index 0 = interim text, 1 = real answer) plus a second system/init. In stream-json, take the last result after the process exits. --output-format json prints only the final one. CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1 avoids this.
- The init `tools` list says "Task", but the tool_use name is "Agent". Match both.
- Plugin agents are namespaced: subagent_type must be "<plugin-name>:<agent>" (e.g. adhocspike:checker). Prompts or skills that tell the model to use a role must use the namespaced name.
- --safe-mode lists --plugin-dir plugins but disables their agents, hooks and skills. --bare leaves only Bash/Edit/Read (no Agent tool) and fires no hooks. Neither works for an adhoc orchestrator.
- --setting-sources project,local silently drops ~/.claude/settings.json, including its `env` block. If the company puts ANTHROPIC_BASE_URL/ANTHROPIC_AUTH_TOKEN there, the worker loses the gateway (and the user's defaultMode/allow rules). Re-inject them with --settings '<json with env + permissions>' (verified that env from --settings is applied).
- Variadic flags (--allowedTools, --disallowedTools, --add-dir, --mcp-config, --plugin-dir style lists) swallow the prompt. Always put `--` before the prompt, or pass the prompt on stdin.
- If stdin is an open pipe with no data, -p waits 3 s and prints a warning. Give workers stdin=/dev/null (Go exec.Cmd with nil Stdin already uses /dev/null).
- Any cwd or file under ~/.claude is a 'sensitive file'. Allow rules and acceptEdits do not apply there; only bypassPermissions or auto can write. Never place adhoc worktrees or scratch dirs under ~/.claude. <repo>/.claude/worktrees/* is fine.
- This user's ~/.claude/settings.json sets permissions.defaultMode=bypassPermissions, and -p inherits it unless --permission-mode is given. Pass the mode explicitly per worker for predictable behavior. `--permission-mode default` is accepted even though --help lists `manual`.
- In -p a denied tool does NOT fail the run: exit 0, is_error=false, and the model explains in `result`. Check result.permission_denials[] and show them in the UI.
- Reusing a --session-id exits 1 with a plain-text stderr error and empty stdout (not JSON). Generate a fresh UUID per new session and use --resume for continuation.
- total_cost_usd is cumulative across turns of one session (persistent stdin worker or --resume). Use model_usage_since_last_result (stream) or diff successive values for per-turn cost.
- --max-budget-usd is checked after a turn completes. A $0.0001 cap still spent $0.0051. Treat it as a soft cap.
- The SessionStart hook_started/hook_response system events from installed plugins appear in stream-json even without --include-hook-events. Parsers must tolerate system events before init.
- The default environment here loads ~34k input tokens per fresh session (plugins, skills and MCP tool schemas) versus ~19k in lean mode. With 20 sessions x 10 agents, lean flags matter for both cost and startup (~5.0 s vs ~2.4 s wall per fresh -p process).
- Peak RSS is ~240-275 MB per claude process (Max RSS counts shared pages, so real footprint is lower; inferred). I did not verify whether in-session subagents spawn extra OS processes; they report task_type local_agent.
- With ANTHROPIC_AUTH_TOKEN/ANTHROPIC_API_KEY set, claude prints '⚠ claude.ai connectors are disabled ...' to stderr. Harmless, but do not treat any stderr output as failure.
- Behind a non-Anthropic ANTHROPIC_BASE_URL, init.served_by_anthropic=false and the built-in 'web-fetch' agent is replaced by a direct WebFetch tool. Remote Control is off (docs). Workflow and Agent still work (observed via the simulated gateway, but with OAuth credentials, so not a real corporate gateway).
- The `ultracode` keyword never triggers from a -p prompt (docs). An explicit 'use the Workflow tool' instruction did run a workflow in -p with bypassPermissions. In -p without bypass/auto/allow rule `Workflow`, the call is denied.
- My simulated gateway forwarded to api.anthropic.com with Anthropic model IDs. A real corporate gateway may use aliases Claude Code doesn't recognize, which can disable effort/xhigh (and therefore ultracode). It may also reject betas (400 'Extra inputs are not permitted') or need ANTHROPIC_DEFAULT_{HAIKU,SONNET,OPUS}_MODEL mapping so `--model haiku` and agent frontmatter `model: haiku` resolve to served names.

RECS:
- Build the orchestration feature on primitives the docs list as available on every provider and that I observed working through a simulated gateway: the Agent tool, --agents JSON or plugin agents, plugin hooks (SubagentStart/SubagentStop/Stop/UserPromptSubmit), skills, --json-schema (StructuredOutput tool, which works with experimental betas disabled), --resume and --session-id. Treat the Workflow tool as an optional accelerator: detect it by checking that init.tools contains "Workflow" and fall back to adhoc's own engine otherwise. Never depend on Remote Control, cloud sessions, /schedule, ultrareview or claude.ai connectors.
- Use two engine call types. (a) Planner: `claude -p --output-format json --json-schema <TaskPlan schema> --no-session-persistence` and read .structured_output. (b) Worker: `claude -p --output-format stream-json --verbose --include-hook-events --session-id <uuid> --plugin-dir <adhoc plugin> --permission-mode <m> --permission-prompts none --allowedTools ... --max-budget-usd N -- <prompt>` with stdin=/dev/null, env CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1. Drive the TUI from system/task_started, task_progress and task_notification and from assistant tool_use events. The final verdict is the last result line plus the exit code.
- For multi-step workers (implement, then fix review comments), prefer one persistent `--input-format stream-json` process per worker over respawning. It saves ~1-2.5 s and repeated cache writes per turn and keeps context. Fall back to `--resume <uuid>` after crash or reboot (it works from any cwd).
- Add a lean mode as the default for engine workers: --strict-mcp-config (plus an explicit --mcp-config when needed) and optionally --setting-sources project,local. When using setting-sources, adhoc must read the user's ~/.claude/settings.json env (ANTHROPIC_BASE_URL, ANTHROPIC_AUTH_TOKEN/API_KEY, ANTHROPIC_DEFAULT_*_MODEL, NODE_EXTRA_CA_CERTS...) and pass it back through --settings JSON or the process env, together with an adhoc-managed permissions allow list. Never use --safe-mode or --bare for workers that need adhoc's plugin.
- Permissions: in the adhoc config, map each role to a permission profile: reviewer is read-only (default mode plus Read/Grep/Glob, `Bash(git diff *)`); implementer gets acceptEdits plus build/test allow rules; ops/remote gets explicit `Bash(ssh <host> *)` rules or opt-in bypassPermissions. Always pass --permission-mode explicitly (this user's global default is bypassPermissions) and surface result.permission_denials in the sidebar as a 'needs approval' state with a one-key re-run that adds the rule.
- Keep all adhoc runtime dirs (worktrees, scratch, plugin) outside ~/.claude, e.g. ~/.local/share/adhoc and <repo>/.claude/worktrees. Workers under ~/.claude cannot write unless bypass is used.
- Write a robust result classifier in Go. ok = exit==0 && !is_error. Error class from api_error_status (401 auth/header mismatch, 404 model, 429/529 rate limit/overload), subtype error_max_budget_usd, terminal_reason, and stderr patterns ('is already in use', 'was read as a value of'). Use fixtures/p-json-error-*.json as unit-test inputs.
- Gateway cost attribution: the corporate gateway sees x-claude-code-session-id (== result.session_id) and x-claude-code-agent-id (== task_started.task_id). Record both in adhoc's DB so per-agent usage can be reconciled with gateway logs. Compute per-turn cost locally from model_usage_since_last_result.
- `adhoc doctor` for the corporate WSL machine should check: ANTHROPIC_BASE_URL and the credential var (AUTH_TOKEN means Bearer, API_KEY means x-api-key), and whether they live in a settings `env` block (needed for background sessions); a `claude -p "reply OK"` probe with error classification; and whether init.tools contains Agent/Task, Workflow and WebSearch. Suggest CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1, CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1 (on 400s), ANTHROPIC_DEFAULT_{HAIKU,SONNET,OPUS}_MODEL (if the gateway uses its own model names), CLAUDE_CODE_AUTO_COMPACT_WINDOW/CLAUDE_CODE_MAX_OUTPUT_TOKENS (if the gateway caps context) and NODE_EXTRA_CA_CERTS (TLS inspection).
- Capacity: the target of 20 sessions x 10 agents fits the per-session subagent cap of 20 (CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS) and the 3-level nesting cap. Budget ~250 MB peak RSS per claude process and ~2.5 s cold start in lean mode. 8 parallel lean cold starts took 2.6 s total on 12 cores. adhoc's engine should cap concurrent fresh -p spawns (e.g. a semaphore of about CPU count) and prefer persistent workers.
- For 'review and implement this feature' auto-orchestration, ship role agents (planner, implementer, tester, reviewer, remote-ops) in adhoc's plugin with explicit `model:` frontmatter and tools lists. Add a skill or --append-system-prompt contract that tells the main session when to fan out with the Agent tool (foreground, or background with explicit waits). Use SubagentStart/SubagentStop hooks to drive the TUI's per-agent rows. Optionally offer an external deterministic flow (planner json-schema, parallel worker -p runs in worktrees, reviewer pass) when the Workflow tool is missing.

FIXTURES:
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-json-schema-result.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-stream-json-schema-structuredoutput-tool.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-stream-json-sayhi.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-stream-json-hooks-partial.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-stream-subagent-foreground.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-stream-subagent-background-forwarded.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-stream-subagent-disable-bg-forced-foreground.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-json-background-subagent-final.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-stream-plugin-agent-hooks.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-stream-bare-init-tools.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-stream-input-two-turns.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-json-resume-result.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-perm-T-default.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-perm-T-default-allowed-touch.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-perm-T-acceptEdits.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-stream-permission-denied.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-json-error-bad-model.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-json-error-max-budget.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-json-error-gateway-401.json
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-gw-subagent.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/p-gw-workflow.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/fixtures/gateway-proxy-request-log.jsonl
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/docs-quotes.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/docs-llm-gateway-protocol.md
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/claude-help.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/s4-summary.txt
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/bin/redact.py
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/bin/logproxy.py
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/bin/perm.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/bin/parallel4.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/bin/streamin.sh
/home/user/.claude/jobs/1eda59e7/tmp/spike-headless/plugin/adhocspike

PAYLOADS:
### 1. --output-format json + --json-schema (abridged; fixtures/p-json-schema-result.json)
{"type":"result","subtype":"success","is_error":false,"num_turns":2,"stop_reason":"tool_use","terminal_reason":"completed",
 "session_id":"451a9f55-1c58-4268-96af-8be37a3eac00","total_cost_usd":0.0073834,"duration_ms":5988,"duration_api_ms":5664,"ttft_ms":3739,
 "usage":{"input_tokens":2,"cache_creation_input_tokens":34586,"cache_read_input_tokens":0,"output_tokens":932,"output_tokens_details":{"thinking_tokens":472},"service_tier":"standard","cache_creation":{"ephemeral_1h_input_tokens":34586,"ephemeral_5m_input_tokens":0}},
 "modelUsage":{"claude-haiku-5-5":{"inputTokens":2,"outputTokens":932,"cacheCreationInputTokens":34586,"costUSD":0.0073834,"contextWindow":1000000,"maxOutputTokens":128000,"provider":"firstParty"}},
 "permission_denials":[],"subagent_stats":{"spawned":0,"requested":{"background":0,"foreground":0,"unset":0},"by_type":{}},
 "result":"{\"tasks\":[{\"id\":\"1\",\"role\":\"implementer\",...}]}",
 "structured_output":{"tasks":[{"id":"1","role":"implementer","goal":"Add a GET /health endpoint ..."},{"id":"2","role":"tester","goal":"..."},{"id":"3","role":"reviewer","goal":"..."}]},
 "credential_expires_at":"<redacted>","result_index":0,"queued_turn_count":0}

### 2. stream-json order, "say hi" (+ --include-hook-events --include-partial-messages adds the [..] lines)
system/hook_started(SessionStart) x2 -> system/hook_response(SessionStart) x2 -> [system/hook_started+response(UserPromptSubmit)] -> system/init -> [system/status{status:"requesting"}]
-> [stream_event message_start{ttft_ms}] -> [content_block_start] -> system/thinking_tokens{estimated_tokens,estimated_tokens_delta} -> [content_block_delta thinking_delta/signature_delta]
-> assistant{content:[thinking]} -> [content_block_stop/start, text_delta...] -> assistant{content:[text]} -> [message_delta, message_stop]
-> rate_limit_event{rate_limit_info{status,resetsAt,rateLimitType,...}} -> [system/hook_started+response(Stop)] -> result/success

### 3. Subagent (fixtures/p-stream-subagent-foreground.jsonl)
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_01MrEi...","name":"Agent","input":{"description":"Check if 3 is prime","prompt":"Answer this question: is 3 prime? ...","subagent_type":"tester","run_in_background":false},"caller":{"type":"direct"}}]},"parent_tool_use_id":null}
{"type":"system","subtype":"task_started","task_id":"a4b24e9d65bf00347","run_id":"0mx0ihfy1-f51da818","tool_use_id":"toolu_01MrEi...","description":"Check if 3 is prime","subagent_type":"tester","is_backgrounded":false,"spawn_depth":1,"task_type":"local_agent","prompt":"..."}
{"type":"user","parent_tool_use_id":"toolu_01MrEi...","agent_id":"a4b24e9d65bf00347","subagent_type":"tester","task_description":"Check if 3 is prime","message":{"content":[{"type":"text","text":"Answer this question: is 3 prime? ..."}]}}
{"type":"system","subtype":"task_updated","task_id":"a4b24e9d65bf00347","patch":{"status":"completed","end_time":1795876475350}}
{"type":"system","subtype":"task_notification","task_id":"a4b24e9d65bf00347","tool_use_id":"toolu_01MrEi...","status":"completed","output_file":"/tmp/claude-UID/<proj>/<session>/tasks/a4b24e9d65bf00347.output","summary":"Yes, 3 is prime because ...","usage":{"total_tokens":22045,"tool_uses":0,"duration_ms":1262}}
{"type":"user","parent_tool_use_id":null,"message":{"content":[{"type":"tool_result","tool_use_id":"toolu_01MrEi...","content":[{"type":"text","text":"[Subagent hand-back] ... Yes, 3 is prime ...\nagentId: a4b24e9d65bf00347 ..."}]}]},"tool_use_result":{"status":"completed","agentId":"a4b24e9d65bf00347","agentType":"tester","resolvedModel":"claude-haiku-5-5","totalTokens":22045,...}}
-- with --forward-subagent-text additionally:
{"type":"assistant","parent_tool_use_id":"toolu_014oy...","agent_id":"a5d4306b1493cad51","subagent_type":"tester","task_description":"Check if 3 is prime","message":{"content":[{"type":"text","text":"Yes, 3 is prime because ..."}]}}
-- background (run_in_background unset): system/background_tasks_changed{tasks:[{task_id,run_id,task_type,subagent_type,description}]}, tool_result "Async agent launched successfully...", result{result_index:0}, ..., second system/init, result{result_index:1}

### 4. Plugin agent + hooks (fixtures/p-stream-plugin-agent-hooks.jsonl)
init.agents: ["adhocspike:checker","claude","Explore","general-purpose","Plan","statusline-setup","web-fetch"]; init.skills includes "adhocspike:hello"; init.plugins[0]={"name":"adhocspike","path":".../plugin/adhocspike","source":"adhocspike@inline","version":"0.0.1"}
Agent input: {"subagent_type":"adhocspike:checker","description":"Check if 3 is prime","prompt":"...","run_in_background":false}
hook stdin seen by SubagentStart/SubagentStop: {"agent_type":"adhocspike:checker","agent_id":"ad1cb02acea71ddcf", ...}
hook events: SessionStart, UserPromptSubmit, SubagentStart, SubagentStop, Stop (hook_name == hook_event for plugin hooks; installed-plugin SessionStart shows hook_name "SessionStart:startup")

### 5. Permission denial (fixtures/p-stream-permission-denied.jsonl, p-perm-T-default.json)
{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"tool_use_id":"toolu_01VK...","content":"Permission for this tool use was denied. It requires approval, and this session has no approval surface — nobody can answer a permission prompt here — so it was denied automatically. The action was NOT performed; do not claim it succeeded, and do not retry it ... What required approval: touch in '/tmp/.../z.txt' needs approval. ..."}]}}
result: {"subtype":"success","is_error":false,"permission_denials":[{"tool_name":"Bash","tool_use_id":"toolu_01VK...","tool_input":{"command":"touch z.txt","description":"Create empty file z.txt in the current directory"}}]}
under ~/.claude: tool_result content "Claude requested permissions to edit /home/<user>/.claude/.../z.txt which is a sensitive file."

### 6. Errors
bad model (exit 1): {"type":"result","subtype":"success","is_error":true,"api_error_status":404,"terminal_reason":"api_error","result":"There's an issue with the selected model (claude-nonexistent-9). It may not exist or you may not have access to it. Run --model to pick a different model."}
budget (exit 1):    {"type":"result","subtype":"error_max_budget_usd","is_error":true,"result":null,"terminal_reason":"budget_exhausted","errors":["Reached maximum budget ($0.0001)"],"total_cost_usd":0.00510291}
gateway 401 (exit 1): {"type":"result","subtype":"success","is_error":true,"api_error_status":401,"terminal_reason":"api_error","result":"Failed to authenticate. API Error: 401 Invalid bearer token"}
dup --session-id (exit 1, stdout empty): stderr "Error: Session ID 3e1bb18f-28e1-4309-99ae-dcc5803decb7 is already in use."

### 7. stream-json INPUT line
{"type":"user","message":{"role":"user","content":"Remember the number 7. Reply OK."}}

### 8. Gateway request as seen by the proxy (fixtures/gateway-proxy-request-log.jsonl; credentials never logged)
{"method":"POST","path":"/v1/messages?beta=true","status":200,
 "headers":{"user-agent":"claude-cli/2.1.332 (external, sdk-cli)","x-app":"cli","anthropic-version":"2023-06-01",
  "x-claude-code-session-id":"7f3b2d95-a3e3-453e-a3ee-a63326a2950c","x-claude-code-agent-id":"a336af0d0893e035c",
  "anthropic-beta":"oauth-2025-04-20,interleaved-thinking-2025-05-14,context-management-2025-06-27,claude-code-20250219,per-turn-control-2026-07-01,mid-conversation-tool-changes-2026-07-01,inline-tools-2026-09-15,advisor-tool-2026-03-01,thinking-token-count-2026-05-13,effort-2025-11-24"},
 "body":{"model":"claude-haiku-5-5","thinking":{"type":"adaptive","display":"omitted"},"output_config_keys":["effort"],"has_context_management":true,"metadata_keys":["user_id"],"n_tools":2}}
DISABLE_EXPERIMENTAL_BETAS=1 -> anthropic-beta "oauth-2025-04-20,interleaved-thinking-2025-05-14,claude-code-20250219,effort-2025-11-24", has_context_management false, n_tools 25 (no deferred loading)
Workflow tool_use input under gateway: {"script":"export const meta = {name:'alpha-beta-parallel', ...}\nphase('Reply')\nconst results = await parallel([() => agent('Reply with exactly one word: ALPHA...', {label:'alpha', phase:'Reply', model:'haiku'}), ...])\nreturn {...}"}; task_started{task_type:"local_workflow", workflow_name:"alpha-beta-parallel"}; task_progress events; final result_index 1 "ALPHA BETA"
```
