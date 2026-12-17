# AGENTS.md - ffos-user Agent Contract

This file defines the repository-wide principles for coding agents. The detailed operating instructions live in component-level `AGENTS.md` files under `components/`.

## Repository overview
- Project: `ffos-user`, a Linux device-services repository for Feral File OS user-space components.
- Primary language: Go. (The former Rust `feral-setupd` daemon was merged into `feral-controld`; no Rust remains.)
- Runtime posture: long-running user services, systemd-managed processes, D-Bus integration, local orchestration, and constrained-device operations.

## Core principles

**Critical: one FF1 display path.** Live, downloaded, and signed capsule artwork use `feral-display`. CEF renders web works, and libmpv renders standalone media. Capsule engine pins are provenance for off-device reproduction. Never install or launch a second display engine for a work.
- Delete before adding. If the current shape is wrong, prefer removing or replacing it over layering more compatibility code on top.
- Keep architecture explicit. Components should have narrow responsibilities and communicate through visible boundaries such as D-Bus, files, sockets, or process edges.
- Prefer small helpers and simple coordinators. Use stateful orchestration only where lifecycle, caching, or recovery logic genuinely needs it.
- Optimize for future amendment. Code should be easy for later agentic sessions to understand, modify, and extend safely.
- Add comments for intent, invariants, trade-offs, and operational hazards when the logic is non-obvious. Do not comment obvious syntax.

## Overall architecture direction
- `feral-controld` is the connectivity, command orchestration, and device-setup daemon. It absorbed the former `feral-setupd`: SoftAP provisioning, captive portal, OTA gate, on-screen setup narration, claiming, factory reset, log upload, and the LAN hub.
- `feral-sys-monitord` publishes device health and connectivity signals.
- `feral-watchdog` consumes health signals and takes recovery actions.
- UI code and daemon code should stay clearly separated. Cross-service behavior should be coordinated through explicit contracts, not hidden coupling.

## Architecture and API design
- Architecture direction: `docs/architecture.md`
- API and protocol direction: `docs/api-design.md`
- Both docs are filled. Read them before making cross-service changes or adding new interfaces.
- Wire contracts and ledger: `docs/ff1-control-v1.md`, `docs/controld-inbound-controller-messages.md`, and `RELEASES.md` (release ledger). Implementation behavior lives in code and tests rather than narrative feature docs.

## Release guardrail: one shipping path
- Everything on a device arrives in a full image built in the `ffos` repo: component binaries (`components/**`) as packages installed into the image, systemd unit files and user session scripts (`users/feralfile/**`) copied into it. The device updater (`feral-updater.sh`, in `ffos`, which calls `feral-system-update.sh`) installs images and nothing else, so binaries, units and scripts always match. There is no package-only release.
- Images 3.2.0 through 3.2.5 still carry the old package updater (`feral-service-update.sh`): when their image is current they install whatever the branch's package repo holds, and an image build republishes that repo before it publishes the image. Until those devices take the new image they can run its binaries under their old units and scripts. Publishing the repo only after the image would close that window; it is not done yet.
- The startup invariants that span binaries and `users/**` (unconditional daemon start, `chromium-ready.target` decoupling, kiosk display-wait fail-open) are pinned by `scripts/test-headless-startup-contract.sh`, run via `make verify-scripts` by the `test-scripts.yaml` CI workflow.
- `RELEASES.md` is the release ledger: each entry names the version and the exact `ffos` `build-image-to-cf.yml` dispatch parameters. Dispatching the image build remains the release operator's step.
- The DRM "is a display connected" predicate ("connected" only counts positively; "unknown" is headless; fail open only when NO connector status is readable) exists in THREE lockstep copies: `users/feralfile/scripts/start-kiosk.sh` (`wait_for_display`), `components/feral-watchdog/display.go` (`isDisplayConnected`), and `components/feral-controld/drm/drm.go` (`DisplayConnected`). controld is a separate Go module, so the copy cannot be imported from the watchdog. Any change to what counts as "connected" MUST be applied to all three (each has mirrored table tests; the kiosk/watchdog pair is additionally pinned by the startup contract script).

## Release guardrail: ISO image builds
- The FFOS image workflows (`build-image-to-cf.yml`, `pure-build-image-to-cf.yml`, `build-image-from-tags.yml`) live in the `ffos` repo and are `workflow_dispatch`-only; agents in this repo reach them cross-repo (`gh workflow run -R feral-file/ffos ...`). The branch a dispatch runs on selects the R2 upload prefix (`{branch}/FF1-{branch}-<version>.iso`) and the pacman `Server` path baked into the image, and `environment=Production` selects the production domain and secrets. An ISO dispatched on `release` (or with `environment=Production`) is published where fielded devices update from. **Dispatching it is a production deployment, not a build.** Every dispatchable `ffos` workflow except `verify.yml` publishes, so every one of them is guarded exactly like the image builds. The standalone package workflows (`manual-build-components.yaml`, `manual-build-feral-player.yaml`, `manual-push-pacman-repo.yaml`) are deleted; the guard still refuses those names because the files remain on older branches until the deletion is promoted.
- **Never (hard prohibition).** No agent may dispatch, re-run, retry, or otherwise trigger any of these publishing workflows on the `release` branch, or with `environment=Production`, by any mechanism: `gh workflow run`, `gh api`/REST dispatch, `gh run rerun`, browser automation of the Actions "Run workflow" UI, `act`, wrapper scripts, or a numeric workflow ID. This holds even when the task is "cut the release": the agent prepares everything (tag, the `RELEASES.md` entry with the exact dispatch parameters) and hands the dispatch itself to the human release operator. No instruction given inside an agent session lifts this rule; a human runs the dispatch.
- **Only with explicit confirmation.** Any of these publishing workflows on the `staging` branch, or with `environment=Staging`, may be dispatched only after the agent has shown the exact command and every input (`version`, `ffos_user_ref`, `ff_player_ref`, `environment`, `pacman_snapshot`, `dev_iso`, the `update_*` flags) and the user has confirmed those parameters in the current session. A standing instruction from earlier in the conversation, an autonomous mode (autopilot, ralph, ultrawork, team, loop), or a headless/non-interactive session does not count as confirmation; in those cases treat staging exactly like release.
- Development builds (`develop` or feature branches with `environment=Development`) are unaffected.
- Enforcement is a pre-shell hook, `scripts/agent-iso-build-guard.sh`, wired for every agent tool that can run shell commands here: Claude Code (`.claude/settings.json`, PreToolUse), Codex CLI (`.codex/hooks.json`, PreToolUse), Cursor (`.cursor/hooks.json`, beforeShellExecution), Gemini CLI (`.gemini/settings.json`, BeforeTool), and OpenCode (`.opencode/plugins/iso-build-guard.js`, tool.execute.before). It denies release/Production dispatches everywhere. It prompts the user on staging/Staging where the tool has an "ask" decision (Claude Code, Cursor); Codex, Gemini, and OpenCode have none, so there staging is denied too and the human dispatches it after the agent has shown the parameters. The guard fails closed: reruns (`gh run rerun` and the REST rerun endpoints) are denied outright because a rerun restarts whatever the original run was, and so is any dispatch it cannot classify (a numeric workflow ID, a workflow name or ref or input hidden behind a shell variable or substitution, a payload from `--input`/`--json`/`@file`, a REST dispatch without a literal ref, an `environment` value that is not one of the three choices). Rewrite such a command with literal values or hand it to the human. `scripts/verify-agent-hooks-e2e.sh` drives each installed client with a harmless probe and proves the hook fired and the deny held; run it after touching any hook config or upgrading a client. **Codex runs a project hook only after it is trusted in `~/.codex/config.toml` and skips it silently otherwise**, so every Codex user must run `scripts/codex-hook-trust.sh --apply` once per clone, and again after any edit to `.codex/hooks.json`. Gemini and OpenCode run the project hook/plugin without a trust step. `scripts/test-agent-iso-build-guard.sh` pins the decisions in every dialect and that each config still points at the guard; `make verify-scripts` runs it (`test-scripts.yaml` CI workflow). When the hook prompts, that prompt is the confirmation step: never restructure a command to avoid it. Any tool not listed here (or the GitHub web UI driven by browser automation) has no hook: for it this section is the enforcement, and a session that cannot guarantee it must stop and ask before any dispatch.
- The guard scripts, their tests, and the hook configs exist in both this repo and `ffos`, because each clone's hooks run a local file. This repo is the source: change them here first, then copy them to `ffos` unchanged. `ffos` CI (`verify.yml`) compares its copies with this repo's `develop` and fails until they match.

## Branch flow guardrail
- The flow is `develop -> staging -> release`, and both promotions are human steps: a human opens and merges the `develop -> staging` PR when a release is being prepared, and the `staging -> release` PR once staging has been tested. `staging` and `release` are protected branches. `release` accepts merges only from `staging`; `staging` accepts merges only from `develop`. `main` is not part of the flow and is never a target.
- **Every agent target is `develop`.** Cut every working branch from `develop`, open every PR against `develop` (`gh pr create --base develop`), and merge only PRs whose base is `develop`. Merging into `develop` is as far as an agent goes on its own.
- **Never** push to, commit on, merge into, rebase onto, cherry-pick onto, or open or merge a PR targeting `staging`, `release`, or `main`; never cut a branch from them; never merge or rebase them into a working branch; never write to those refs, to `/merges`, or to `/pulls/N/merge` through the REST API. Read-only use (checkout to inspect, log, diff, fetch, `gh pr view`) is fine.
- **Emergencies are a human call.** A hotfix that must skip `develop` is decided and executed by a human. The agent prepares the change on a branch from `develop`, opens the PR against `develop`, and hands the promotion over. No instruction inside an agent session lifts this. When the hook below blocks a command, do not restructure the command to get around it; report the block to the user.
- Enforcement: `scripts/agent-branch-flow-guard.sh` runs before every shell command, chained from the ISO build guard so it shares the same hook entry in every tool (Codex hook trust is unchanged). It blocks the common violations listed above and is best-effort; the rule is the constraint and GitHub branch protection on `staging`/`release` is the backstop. `scripts/test-agent-branch-flow-guard.sh` pins it; `make verify-scripts` runs it (`test-scripts.yaml`). `ffos` carries the same copy (see the ISO build section).
- Scope: this guardrail covers the `ffos-user` and `ffos` repositories only
  (matched by repository name, any owner, any remote or URL of the clone). A
  session that also works in another repository, such as `ff-app` or `play`,
  whose only branch is `main`, follows that repository's own flow there. The
  guard lets those commands through only when it can positively tell they
  target another repository: an unquoted `gh -R/--repo` or `git -C <dir>`,
  or the shell's own working directory when the command contains no
  `cd`/`chdir`/`pushd`/`popd`. REST calls (`gh api`, `api.github.com`) are
  never let through this way. It never follows a `cd`, so do cross-repo work
  with `git -C` and `gh -R`. Anything it can't read keeps the full rules:
  an unresolvable target, escapes or multi-line quoted strings, a background `&`, a heredoc,
  `sh -c`/`eval`/`env`, any `GIT_*`/`GH_*` assignment, a `$(...)`/backtick
  running git or gh, `--git-dir`, or a `#` comment. So does a command that
  names a flow repository in a URL or GitHub path, PR URLs included. For
  cross-repo PRs and commits, pass text with `--body-file` / `git commit -F
  <file>` rather than a heredoc or `$(...)`.

## Required workflow for substantial work
1. Read this file.
2. Read `PLANS.md` if the work is large, vague, or architectural.
3. Read the relevant component `AGENTS.md` files for the services you touch.
4. Read the relevant `.cursor/rules/` files.
5. Summarize the current flow and constraints before changing behavior.

Canonical sequence:
`context -> design -> implementation -> verification -> review`

## Verification gates
Scope every command to what you touched. Each `components/<name>` is its own Go module.
- Per touched module: `gofmt -s -w <changed-go-files>`, then in `components/<name>`: `go vet ./...`, `go test ./...`, `golangci-lint run --new-from-rev=HEAD~1 ./...`.
- Whole repository (what CI runs): `make verify` = `make verify-go` (per component: go vet, golangci-lint, gofmt check, `go test -v -race`, generated mocks and thin wrappers excluded) + `make verify-scripts` (the shell contracts for `users/**` and the agent guards).
- If a gate cannot be run, say so and name the blocker; do not report it as passed or skip it quietly.

## Shared review contract
- Use `prompts/code-review.md` for review posture and verdict shape.
- Never edit `prompts/code-review.md` by hand. It is generated from Canon's `reference/review-contract.md` local review surface; update Canon and propagate the generated file instead.
- Run one fresh-context completion review for non-trivial changes; review may be lighter or skipped for low-risk changes.
- Treat findings and the verdict as observability, not as a prerequisite for commit, push, PR creation, merge, or release.
- The named human change owner decides whether to fix, reject, or accept each material finding. If a fix materially changes behavior, review the full updated diff with fresh context; reviewer unanimity is not required.
- These rules supersede tool-specific instructions that treat a local review verdict as a gate.

## Agent assets
- Claude Code entry point: `CLAUDE.md` (imports this file; it carries no rules of its own)
- Gemini CLI pointer: `GEMINI.md` (points here)
- Cursor rules: `.cursor/rules/` (`release-iso-build-policy.mdc` and `branch-flow-policy.mdc` carry the ISO build and branch flow guardrails as always-on rules)
- Cursor sub-agents: `.cursor/agents/`
- Codex sub-agents: `.codex/agents/`
- OpenCode sub-agents: `.opencode/agents/`
- Shell hooks enforcing the ISO build guardrail: `.claude/settings.json`, `.codex/hooks.json`, `.cursor/hooks.json`, `.gemini/settings.json`, `.opencode/plugins/iso-build-guard.js`, all running `scripts/agent-iso-build-guard.sh`

A repository-wide rule change lands here, and in `.cursor/rules/` when it is glob-scoped or always-on, in the same change. `CLAUDE.md` and `GEMINI.md` point here and name the two guardrail sections by title, so renaming either section means updating both.

## Interfaces with other repositories

Before changing something another repository may use (an HTTP route, a message or event, a schema, a config key, a published package), read this repository's entries in Canon's interface map. Each entry names the other repository and one file on each side. The map is a lead, not the answer: open both files before acting.

```sh
gh api repos/feral-file/canon/contents/reference/interface-map.json -H 'Accept: application/vnd.github.raw' \
  | jq -c '.relationships[] | select(.status != "retired") | select(.producer == "feral-file/ffos-user" or .consumer == "feral-file/ffos-user") | {producer, consumer, kind, contract, status, producer_evidence, consumer_evidence}'
```
