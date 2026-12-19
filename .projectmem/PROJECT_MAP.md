# Project Map - hypomnema

Status: maintained manually.

## Project purpose
Hypomnema preserves forge issue and pull request discussions, reviews, labels, and milestones inside an independent orphan `forge-history` branch in the source Git repository.

## Stack
- Tags: go (standard library only; zero third-party Go dependencies)
- Detected from: go.mod

## Structure
- `cmd/git-forge/` — CLI entry point (`archive`, `sync`, `sync --full`, `status`, `verify`, `inspect`, `snapshot import`, `version`, `help`) and offline E2E suite (`e2e_test.go`)
- `internal/archive/` — M0 archive contract (v1 schemas, canonical JSON codec, strict UTF-8/duplicate-key checks, relational validation, safe complete-transcript Markdown with root catalog)
- `internal/gitstore/` — M1 isolated Git plumbing storage engine (`ExpectedParentOID`, remote discovery, atomic ref transactions, push-risk diagnostics, offline inspection, cross-platform Windows env/path handling)
- `internal/github/` — M2/M3 concrete GitHub.com REST `2026-03-10` collector, incremental sync engine, pagination truncation recovery, full reconciliation, and timeline corroboration for stale comment counters
- `scripts/build-release.go` — reproducible stdlib-only 5-target release builder emitting `SHA256SUMS`
- `.github/workflows/` — CI (`ci.yml`) and tag-gated release (`release.yml`) workflows
- `docs/` — user guide, archive contract, storage engine, GitHub sync/collector guide, release guide, and architectural decisions
- `CHANGELOG.md` — prepared v0.1.0 release notes (untagged)
- `research/` — local untracked research reports (kept out of Git via `.git/info/exclude`)

## Key first reads
- `AGENTS.md`
- `docs/user-guide.md`
- `docs/archive-contract.md`
- `docs/storage-engine.md`
- `docs/github-sync.md`
- `docs/releasing.md`
- `docs/decisions.md`
