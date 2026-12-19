# projectmem - hypomnema

_Last updated: 2026-12-19_

## Project purpose
Hypomnema preserves forge issue and pull request discussions, reviews, labels, and milestones inside an independent orphan `forge-history` branch in the source Git repository.

## Recent issues
- [DONE] #0001 gitstore.Publish re-reads localTip without pinning the parent loaded before long network crawls [internal/gitstore/publish.go:55] (fixed)
- [DONE] #legacy_c085 Legacy issue: fix(gitstore): avoid stderr race in ref transaction and tighten HEAD checks (fixed)
- [DONE] #legacy_521b Legacy issue: feat(archive): add snapshot validation, safe transcript Markdown, and fixtures (fixed)
- [DONE] #legacy_3722 Legacy issue: fix(archive): close remaining Markdown, Unicode case-fold, and additive-preservation gaps (fixed)
- [DONE] #legacy_30d0 Legacy issue: fix: harden archive JSON validation, Markdown sanitization, and Git ref/push-risk checks (fixed)

## Decisions
- D-6: Implement GitHub.com REST 2026-03-10 directly in internal/github without premature multi-provider interfaces; keep storage HTTP-agnostic. [internal/github/]
- D-7: Pin ExpectedParentOID in gitstore.PublishOptions across network crawls and fail closed with ErrConcurrentModification if archive tip moves mid-run. [internal/gitstore/publish.go:55]
- D-8: Detect capped updated-ascending streams (full terminal page, 422, cap threshold + descending probe), recover via overlapping intra-run since windows separate from run.start checkpoint, and fail closed on equal-timestamp saturation without advancing +1s. [internal/github/pagination.go]
- D-9: Maintain independent per-family checkpoints at run.start with overlap (default 300s), refresh affected PRs/reviews on sync, revisit all reviews and probe absent records (410/301/404/absent) on sync --full, retain prior bytes on uncertainty, and clear unconfirmed on re-observation. [internal/github/collect.go]
- D-12: Reproducible stdlib-only 5-target release packaging (CGO_ENABLED=0, -trimpath, fixed epoch, sorted SHA256SUMS) and case-insensitive Windows env/path isolation. [scripts/build-release.go]
- D-13: Corroborate stale GitHub REST issues.comments counters via non-capped /issues/{N}/timeline; fail closed on missing IDs or capped pages, else record provider_comment_count_discrepancy in manifest.limitations. [internal/github/collect.go]

## Notes
- docs: document archive contract, storage engine, and architectural decisions
- Merge: perf(gitstore): load parent tree map with one recursive ls-tree call
- New feature: feat(projectmem): version track projectmem files [.gitignore]
- gotcha: GitHub Link headers return numeric /repositories/<id>/ URLs and /issues uses cursor after= with no last link; validate both forms and follow next verbatim [internal/github/pagination.go]
- gotcha: PR ordinary comments store parent.id as PullRequest.ID not provider.issue_id, and has_issues=false still serves PR markers and ordinary PR comments on /issues [internal/github/collect.go]
- gotcha: PENDING reviews and any inline review_comments referencing them (plus replies to filtered comments) must be excluded before snapshot validation [internal/github/collect.go]
- Merge: fix: close review boundary and coverage gaps
- New feature: feat(cli): refine help, flags, progress, status/verify diagnostics, and error hints [cmd/git-forge/main.go]
- gotcha: GitHub REST issues.comments counter can stay higher than visible comments (e.g. cli/go-gh#2 reports 6 while /comments, /timeline, GraphQL, and Web UI return 0); timelineEventDTO.ID must be *FlexibleID because non-commented events may have null id. [internal/github/collect.go]
- gotcha: grep -Eq '^...$' validates line-by-line and allows multiline workflow_dispatch inputs to inject into GITHUB_OUTPUT; use LC_ALL=C POSIX case patterns across the whole string. [.github/workflows/release.yml]

## Key files
- `internal/github/collect.go`
- `internal/archive/markdown.go`
- `internal/gitstore/publish.go`
- `internal/github/pagination.go`
- `internal/gitstore/pushrisk.go`
- `docs/archive-contract.md`
- `internal/gitstore/store_test.go`
- `internal/gitstore/env.go`
- `cmd/git-forge/main.go`
- `docs/decisions.md`
- `internal/archive/jsoncodec.go`
- `internal/archive/snapshot.go`
- `internal/archive/archive_test.go`
- `internal/gitstore/ownership.go`
- `internal/gitstore/git.go`
- `cmd/git-forge/main_test.go`
- `internal/archive/markdown_test.go`
- `internal/github/client_test.go`
- `internal/github/adversarial_test.go`
- `README.md`

## Open questions
- None logged yet.
