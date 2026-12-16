# CLAUDE.md

@AGENTS.md

`AGENTS.md`, imported above, is the repository contract for every coding
agent, Claude Code included. This file adds no rules; change `AGENTS.md`.

Two of its sections are mandatory above all else:

- "Release guardrail: ISO image builds": never dispatch any publishing
  workflow on the `release` branch or with `environment=Production`, and
  dispatch a `staging` build only after showing every input and getting the
  user's confirmation in this session.
- "Branch flow guardrail": branch from `develop`, open PRs against `develop`,
  merge only into `develop`.

Build layers are documented in `README.md`, device update and recovery flows
in `docs/`, and archiso specifics in `.cursor/rules/archiso-development.mdc`.
