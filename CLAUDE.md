# CLAUDE.md

@AGENTS.md

`AGENTS.md`, imported above, is the repository contract for every coding
agent, Claude Code included. This file adds no rules; change `AGENTS.md`.

Two of its sections are mandatory above all else:

- "Release guardrail: ISO image builds": never dispatch any `ffos` publishing
  workflow on the `release` branch or with `environment=Production`, and
  dispatch a `staging` build only after showing every input and getting the
  user's confirmation in this session.
- "Branch flow guardrail": branch from `develop`, open PRs against `develop`,
  merge only into `develop`.

Where the detail lives:

- Rules by area: `.cursor/rules/*.mdc`. Read the ones whose `globs` match the
  files you touch.
- Sub-agent roles for the Agent tool (`reviewer`, `planner-researcher`,
  `go-rust-maintainer`): `.codex/agents/`.
- Per-component instructions: `components/*/AGENTS.md`.
- Review posture: `prompts/code-review.md`. Execution plans: `PLANS.md`.
