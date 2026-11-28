---
name: orchestrate
description: Orchestrate a multi-step task by splitting it into roles and delegating to the adhoc-spike researcher and reviewer subagents in parallel. Use when asked to "review and implement" or for any task with independent subtasks.
---

# Orchestrate

1. Split the request into independent subtasks.
2. Launch one Agent tool call per subtask IN THE SAME MESSAGE so they run in parallel:
   - fact-finding -> subagent_type `adhoc-spike:researcher`
   - verification -> subagent_type `adhoc-spike:reviewer`
3. Wait for all results, then synthesize a short summary for the user.
