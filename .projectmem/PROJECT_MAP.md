# Project Map - hypomnema

Status: maintained manually.

## Project purpose
Hypomnema preserves forge issue and pull request discussions, reviews, labels, and milestones inside an independent orphan `forge-history` branch in the source Git repository.

## Stack
- Tags: go (standard library only; zero third-party Go dependencies)
- Detected from: go.mod

## Structure
- `cmd/git-forge/` — CLI entry point (`archive`, `sync`, `sync --full`, `status`, `verify`, `inspect`, `snapshot import`, `version`)
- `internal/archive/` — M0 archive contract (v1 schemas, canonical JSON codec, strict UTF-8/duplicate-key checks, relational validation, safe complete-transcript Markdown)
- `internal/gitstore/` — M1 isolated Git plumbing storage engine (`ExpectedParentOID`, remote discovery, atomic ref transactions, push-risk checks, offline inspection)
- `internal/github/` — M2/M3 concrete GitHub.com REST `2026-03-10` collector, incremental sync engine, pagination truncation recovery, and full reconciliation
- `docs/` — archive contract, storage engine, GitHub sync/collector guide, and architectural decisions
- `research/` — local untracked research reports (kept out of Git via `.git/info/exclude`)

## Key first reads
- `AGENTS.md`
- `docs/archive-contract.md`
- `docs/storage-engine.md`
- `docs/github-sync.md`
- `docs/decisions.md`
