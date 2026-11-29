#!/usr/bin/env python3
"""Summarize an orchestrated claude session from its transcript (read-only).

Usage: orch-evidence.py TRANSCRIPT.jsonl

scripts/smoke-real.sh --orchestrate runs it on the session's transcript under
~/.claude/projects. It prints, each line prefixed with "smoke: ":

  - how often adhoc's orchestration protocol reached the model
    (hook_additional_context attachments carrying the marker);
  - the Agent calls of the main conversation: how many, in how many
    assistant messages, the most in one message (a parallel launch), and
    whether a reviewer or tester agent was used;
  - the tools the orchestrator called itself;
  - every Agent call (subagent_type, description, message id suffix);
  - excerpts of the orchestrator's first and last reply.

Subagent records (isSidechain) are ignored; malformed lines are skipped.
"""

import json
import sys

MARKER = "[adhoc] Orchestration mode is ON"
# orchestrate.Reminder: later prompts of a conversation that has the protocol.
REMINDER = "keep following the [adhoc] orchestration protocol given earlier"
VERIFIERS = {"adhoc:reviewer", "adhoc:tester"}


def clip(s, n=700):
    s = " ".join(s.split())
    return s if len(s) <= n else s[: n - 1] + "…"


def main(path):
    injected, reminders, calls, own, texts = 0, 0, [], [], []
    with open(path, encoding="utf-8") as f:
        for line in f:
            try:
                r = json.loads(line)
            except ValueError:
                continue
            if not isinstance(r, dict) or r.get("isSidechain"):
                continue
            a = r.get("attachment")
            if isinstance(a, dict) and a.get("type") == "hook_additional_context":
                content = json.dumps(a.get("content"), ensure_ascii=False)
                if MARKER in content:
                    injected += 1
                    reminders += REMINDER in content
            if r.get("type") != "assistant":
                continue
            m = r.get("message") or {}
            for c in m.get("content") or []:
                if not isinstance(c, dict):
                    continue
                if c.get("type") == "tool_use" and c.get("name") in ("Agent", "Task"):
                    i = c.get("input") or {}
                    calls.append((str(m.get("id") or r.get("uuid")), i.get("subagent_type", ""), i.get("description", "")))
                elif c.get("type") == "tool_use":
                    own.append(c.get("name", "?"))
                elif c.get("type") == "text" and c.get("text", "").strip():
                    texts.append(c["text"])

    per = {}
    for mid, _, _ in calls:
        per[mid] = per.get(mid, 0) + 1
    types = {t for _, t, _ in calls}
    print(
        f"smoke: transcript: protocol injected {injected}x ({reminders} of them the one-line reminder); {len(calls)} Agent call(s) in {len(per)} message(s), "
        f"most in one message: {max(per.values(), default=0)}; "
        f"reviewer/tester used: {'yes' if VERIFIERS & types else 'no'}; "
        f"orchestrator's own tools: {', '.join(own) or 'none'}"
    )
    for mid, t, d in calls:
        print(f"smoke:   Agent({t}) {clip(d, 80)} [message …{mid[-6:]}]")
    if texts:
        print("smoke: orchestrator's first reply: " + clip(texts[0]))
        print("smoke: orchestrator's last reply: " + clip(texts[-1]))


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("usage: orch-evidence.py TRANSCRIPT.jsonl")
    main(sys.argv[1])
