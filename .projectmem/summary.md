# projectmem - hypomnema

_Last updated: 2026-12-20_

## Project purpose
Hypomnema preserves forge issue and pull request discussions, reviews, labels, and milestones inside an independent orphan `forge-history` branch in the source Git repository.

## Recent issues
- [OPEN] #0003 v0.1.0 release build passed, but publish job runs gh release create without a checkout or --repo and fails with fatal: not a git repository. [.github/workflows/release.yml:93] (open)
  - Failed attempt: Downloaded tagged workflow artifacts and verified all five checksums, then retried release creation with explicit repository. GitHub returned HTTP 500.
- [DONE] #0023 Git 2.36 rejects the ref transaction correctly but old hook stderr skips ErrHookRejected classification [internal/gitstore/publish.go] (fixed)
- [DONE] #0022 Manual archive push examples can send annotated tags and guide intro names the wrong version [docs/user-guide.md] (fixed)
- [DONE] #0021 Migration recovery helpers fail the parent test from a subtest goroutine [cmd/git-forge/e2e_test.go] (fixed)
- [DONE] #0020 Verify rejects archive-only checkouts of named branches [internal/gitstore/inspect.go] (fixed)
- [DONE] #0019 Manifest validation omits malformed unconfirmed entries [internal/archive/validate.go] (fixed)
- [DONE] #0018 Offline ref selection reports raw Git errors on symbolic cycles [internal/gitstore/inspect.go] (fixed)
- [DONE] #0017 Status inventory misparses CRLF Git output [internal/gitstore/status_refs.go] (fixed)
- [DONE] #0016 Bare status accepts invalid manifests and misses nested remote names [internal/gitstore/inspect.go] (fixed)
- [DONE] #0015 Git 2.36 rejects the existing --no-lazy-fetch prefix before symbolic-ref probes can run [internal/gitstore/git.go] (fixed)
- [DONE] #0014 Git 2.36–2.38 rejects symbolic-ref recursion flags used by stacked archive status and write paths [internal/gitstore/git.go] (fixed)
- ...and 16 older fixed issues not shown (`pjm search`, or `get_issue(issue_id)` via MCP)

## Decisions
- D-6: Implement GitHub.com REST 2026-03-10 directly in internal/github without premature multi-provider interfaces; keep storage HTTP-agnostic. [internal/github/]
- D-7: Pin ExpectedParentOID in gitstore.PublishOptions across network crawls and fail closed with ErrConcurrentModification if archive tip moves mid-run. [internal/gitstore/publish.go:55]
- D-8: Detect capped updated-ascending streams (full terminal page, 422, cap threshold + descending probe), recover via overlapping intra-run since windows separate from run.start checkpoint, and fail closed on equal-timestamp saturation without advancing +1s. [internal/github/pagination.go]
- D-9: Maintain independent per-family checkpoints at run.start with overlap (default 300s), refresh affected PRs/reviews on sync, revisit all reviews and probe absent records (410/301/404/absent) on sync --full, retain prior bytes on uncertainty, and clear unconfirmed on re-observation. [internal/github/collect.go]
- D-12: Reproducible stdlib-only 5-target release packaging (CGO_ENABLED=0, -trimpath, fixed epoch, sorted SHA256SUMS) and case-insensitive Windows env/path isolation. [scripts/build-release.go]
- D-13: Corroborate stale GitHub REST issues.comments counters via non-capped /issues/{N}/timeline; fail closed on missing IDs or capped pages, else record provider_comment_count_discrepancy in manifest.limitations. [internal/github/collect.go]
- Distribute Hypomnema through the existing Homebrew tap using a source formula pinned to the released source tarball digest. Stage the tap as a draft until the upstream tag exists and the formula passes tap CI. [docs/releasing.md]
- Use read-only status --all for named archive refs. Compare branch-name peers by provider, instance, and repository ID; warn about malformed peers and keep live remote freshness unknown. [internal/gitstore/status_refs.go]
- Use --archive-name with lowercase ASCII labels to select an independent forge-history-<name> branch. Scope writes and tracking to that branch while preserving default targeting, origin binding and the v1 tree. [internal/gitstore/git.go]
- Verify archive migrations against a saved inventory of intended refs, provider identities, and tip OIDs. Transfer exact refs via Git and compare the recovered inventory, since successful per-ref verification cannot detect an omitted sibling history. [docs/user-guide.md]
- Keep the Git 2.36 floor. Use direct symbolic-ref probes on Git 2.39+ and validated loose-ref fallback for failed recursive probes on older Git. Disable Git transports before 2.45 and retain --no-lazy-fetch on newer versions. [internal/gitstore/git.go]

## Notes
- New feature: feat(cli): refine help, flags, progress, status/verify diagnostics, and error hints [cmd/git-forge/main.go]
- gotcha: GitHub REST issues.comments counter can stay higher than visible comments (e.g. cli/go-gh#2 reports 6 while /comments, /timeline, GraphQL, and Web UI return 0); timelineEventDTO.ID must be *FlexibleID because non-commented events may have null id. [internal/github/collect.go]
- gotcha: grep -Eq '^...$' validates line-by-line and allows multiline workflow_dispatch inputs to inject into GITHUB_OUTPUT; use LC_ALL=C POSIX case patterns across the whole string. [.github/workflows/release.yml]
- v0.1.0 published from merged commit 188e4ed34a8e. All five downloaded archives matched the CI SHA256SUMS. The tag release workflow built successfully, then required manual publication with an explicit repository because its publish job has no Git checkout. [.github/workflows/release.yml]
- Homebrew brew pr-pull run 50602413302 landed Formula/hypomnema.rb and both bottles on main, then closed tap PR #13 through the action. Both downloaded bottle digests match the formula. [docs/releasing.md]
- GitHub PR #18 opened for scoped offline archive status and inventory at 78bf4d4. Independent local review cleared all blockers; full Go race suite and vet passed. [internal/gitstore/status_refs.go]
- GitHub PR #19 implements independent named v1 archive branches, stacked on PR #18 at 78bf4d4. Independent review cleared head 23124c8 after named diagnostic fixes; the race suite and vet passed. [docs/storage-engine.md]
- gotcha: Explicit Git push refspecs still follow eligible annotated tags when push.followTags is enabled. Use --no-follow-tags when an archive transfer must include only the reviewed branches. [docs/user-guide.md:364]
- Pushed the review fixes for PRs #18, #19 and #20 atomically with fast-forward updates at 50ca136, b17b581 and 8a199f3. GitHub confirmed the original PR bases. The final stack passed race and vet on Git 2.56.1 and upstream Git 2.36.0.
- Merge: Merge pull request #20 from curedbylethe/docs/archive-migration

## Key files
- `cmd/git-forge/main.go`
- `internal/gitstore/status_refs.go`
- `internal/gitstore/publish.go`
- `docs/user-guide.md`
- `internal/github/collect.go`
- `cmd/git-forge/main_test.go`
- `internal/gitstore/git.go`
- `internal/gitstore/inspect.go`
- `docs/decisions.md`
- `internal/archive/markdown.go`
- `internal/gitstore/pushrisk.go`
- `internal/gitstore/store_test.go`
- `docs/storage-engine.md`
- `internal/github/pagination.go`
- `internal/archive/validate.go`
- `docs/archive-contract.md`
- `internal/gitstore/env.go`
- `.github/workflows/release.yml`
- `docs/releasing.md`
- `README.md`

## Open questions
- None logged yet.
