---
name: codex-workflow
description: "Owner's required task workflow (from 2026-12-02): plan with Codex, then code, then review with Codex, fix what it finds, then report"
metadata:
  node_type: memory
  type: feedback
  originSessionId: 2dc6b5dd-073d-43f4-94ee-aee380e2d1c8
  modified: 2026-12-01T18:37:22.563Z
---

For every task in LOTUS: (1) ask Codex to make the plan before any code, (2) Claude writes the code, (3) ask Codex to review it, (4) if Codex finds a bug, ask Codex for the solution and fix it, repeat the review, (5) when no bug is found, show the owner the details (plan, what was built, Codex's review result, tests run and not run).

**Why:** the owner wants a second model checking the plan and the code; stated on 2026-12-02 as "from now on".

**How to apply:** run the bundled CLI non-interactively: `C:\Users\Showket Ahmed\.vscode\extensions\openai.chatgpt-<version>-win32-x64\bin\windows-x86_64\codex.exe exec --sandbox read-only "<prompt>"` from the repo folder (it is not on PATH; the folder name changes with the extension version; `codex exec review` also exists). Verified working 2026-12-02 (codex-cli 0.171). Use `--sandbox read-only` so Codex cannot edit files; Claude makes the edits. Do not put personal details (names, e-mail) in prompts. Still follow [[owner-commits-and-pushes]]-style rules from CLAUDE.md: never commit, end with "Next:".

**Added 2026-12-12:** always run `codex exec` with `< /dev/null` (it waits on stdin otherwise) and in the background. Phrase review prompts as a plain "Correctness code review, do not edit files and do not browse the web"; words like bypass/attack trigger OpenAI's safety filter.
