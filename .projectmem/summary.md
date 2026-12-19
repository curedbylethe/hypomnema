# projectmem - hypomnema

_Last updated: 2026-12-19_

## Project purpose
Hypomnema preserves forge issue and pull request discussions, reviews, labels, and milestones inside an independent orphan `forge-history` branch in the source Git repository.

## Recent issues
- [DONE] #legacy_c085 Legacy issue: fix(gitstore): avoid stderr race in ref transaction and tighten HEAD checks (fixed)
- [DONE] #legacy_521b Legacy issue: feat(archive): add snapshot validation, safe transcript Markdown, and fixtures (fixed)
- [DONE] #legacy_3722 Legacy issue: fix(archive): close remaining Markdown, Unicode case-fold, and additive-preservation gaps (fixed)
- [DONE] #legacy_30d0 Legacy issue: fix: harden archive JSON validation, Markdown sanitization, and Git ref/push-risk checks (fixed)

## Decisions
- No decisions logged yet.

## Notes
- chore: initialize repository structure and workflow config
- feat(archive): define v1 archive schemas, types, paths, and strict JSON codec
- feat(gitstore): implement isolated Git storage engine and offline inspection
- test(gitstore): add P0 adversarial storage and portability tests
- feat(cli): add git-forge offline CLI for snapshot import, status, verify, and inspect
- docs: document archive contract, storage engine, and architectural decisions
- Merge: perf(gitstore): load parent tree map with one recursive ls-tree call

## Key files
- `internal/archive/markdown.go`
- `docs/archive-contract.md`
- `internal/archive/jsoncodec.go`
- `internal/archive/snapshot.go`
- `internal/archive/archive_test.go`
- `internal/gitstore/publish.go`
- `internal/gitstore/ownership.go`
- `internal/archive/markdown_test.go`
- `README.md`
- `internal/archive/types.go`
- `internal/archive/validate.go`
- `internal/gitstore/git.go`
- `internal/gitstore/env.go`
- `internal/gitstore/pushrisk.go`
- `internal/gitstore/inspect.go`
- `internal/gitstore/adversarial_test.go`
- `cmd/git-forge/main.go`
- `docs/decisions.md`
- `docs/storage-engine.md`
- `AGENTS.md`

## Open questions
- None logged yet.
