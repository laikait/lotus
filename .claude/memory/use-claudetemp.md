---
name: use-claudetemp
description: Test, scratch and temp files go under E:\ClaudeTemp; memory notes live in the workspace (.claude/memory)
metadata:
  type: feedback
---

The owner said (2026-12-11): use E:\ClaudeTemp for test and temp files. On 2026-12-12 they said: keep memory in the workspace (they are changing their OS).

**Why:** scratch work stays in one known place; memory must travel with the repository to the new machine.

**How to apply:** throwaway instances, test configs, Codex prompt files, logs go in E:\ClaudeTemp\<task>\ (on a new machine use any short scratch folder outside the repo). Memory notes go in `.claude/memory/` in the repo, with `MEMORY.md` as the index. See also [[codex-workflow]].
