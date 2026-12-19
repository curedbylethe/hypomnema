# Changelog

All notable changes to Hypomnema are documented in this file.

## [0.1.0] - Unreleased (prepared for release; not yet tagged)

### Added

- **Archive Contract (M0, format v1):**
  - Canonical UTF-8, 2-space indented JSON schemas embedded under `schemas/1/manifest.json` and `schemas/1/record.json` (JSON Schema 2020-12).
  - String native provider IDs, explicit nullable fields, separate `pull_request.id` and `provider.issue_id`, nullable `head.repo`, and strict UTF-8 / lone-surrogate / recursive duplicate-key / Unicode case-fold / additive unknown v1 field preservation checks.
  - Full relational validation across `(kind, id)`, shared issue/PR numbers, parent links, labels, milestones, inline reply graphs, `unconfirmed[].path`, and optional patch metadata.
  - Deterministic, safely rendered complete-transcript Markdown views (`README.md`, `issues/<N>/README.md`, `pulls/<N>/README.md`) neutralizing raw HTML, remote/reference images, reference definitions, dangerous link schemes (including multiline nested-paren destinations), heading hijacking (including tab-indented containers), unclosed code fences, and bidi/control characters.
  - Root catalog sections for labels, milestones, issues, pull requests, review parent ratios, unconfirmed inline comments, edited timestamps, and plain-Git offline inspection recipes.
- **Git Storage Engine (M1):**
  - Isolated installed-Git plumbing (`hash-object -w --no-filters --stdin-paths`, depth-batched incremental `mktree -z --batch` with subtree reuse, `commit-tree`, conditional `update-ref --no-deref --stdin`).
  - Independent orphan `refs/heads/forge-history` branch (0-parent root, 1-parent linear chain) preserving source refs, `HEAD`, index, working tree, and `.git/config` unchanged.
  - Hostile inherited Git environment rejection (including case-insensitive Windows handling and `GIT_EXEC_PATH` validation), allowlisted child environment stripping tokens, CRLF-safe parsing, and slash-normalized staging paths.
  - Branch ownership, linked-worktree, symbolic-ref, namespace-collision, and optimistic `ExpectedParentOID` concurrency checks.
  - Remote-tracking archive discovery and continuation without creating a second orphan root, plus divergence/staleness stops.
  - Read-only push-risk diagnostics (`push.default=matching`, `mirror=true`, broad/wildcard refspecs skipping negative exclusions, explicit archive push refspecs, `branch.forge-history.remote`/`pushRemote`, multiple/rewritten push URLs with credential redaction, existing remote archive refs).
  - Offline `status`, `verify`, and `inspect` separating integrity, freshness, coverage, uncertainty, and known exclusions/limitations, with numeric sorting in `inspect list` and non-failing `remotes_diverged` reporting in `status`.
- **GitHub.com Collector & Incremental Sync (M2/M3):**
  - Concrete GitHub.com REST `2026-03-10` collector with preflight/postflight identity and feature-flag checks, read-only token loading (`--token-file`, `HYPOMNEMA_GITHUB_TOKEN`, `GITHUB_TOKEN`, `GH_TOKEN`), SAML SSO fail-closed handling, token scrubbing, and redirect blocking.
  - Single-pass strict JSON validation on API responses and conflict-resolved native ID verification in updated-stream pagination.
  - Pagination truncation detection (HTTP `422`, terminal full pages, descending probe, boundary tie verification) with overlapping intra-run `since` recovery and fail-closed equal-timestamp saturation guards.
  - Independent per-family checkpoints (`run.start` with overlap; explicit `0` supported), affected-parent PR/review refresh, newly enabled family backfill, rename alias retention, owner/visibility reauthorization, and full reconciliation probes (`provider_deleted_410`, `transferred`, `probe_unavailable`, `absent_in_full_scan`).
- **CLI Experience, Validation, and Reproducible Packaging (M4/M5):**
  - Structured `help <command>` and `-h`/`--help` output (exit `0` on `stdout`), strict positional argument validation, flexible flag placement for `inspect`, build metadata in `version`, per-phase progress reporting, `SIGINT`/`SIGTERM` cancellation (`exit 130`), pre-write disclosure with repository push-risk diagnostics, and actionable error hints.
  - End-to-end offline tests for failure recovery, cancellation, concurrent writers, storage hazards, disposable-remote portability, clone continuation, shallow-clone rejection, and unpublished sensitive-data incident rehearsal.
  - Reproducible stdlib-only release builder (`scripts/build-release.go`) targeting `darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`, and `windows/amd64` with `SHA256SUMS`, plus GitHub Actions CI and release workflows.
  - Comprehensive user guide (`docs/user-guide.md`) and release guide (`docs/releasing.md`).

### Notes

- Zero third-party Go dependencies (standard library only).
- Metadata-only profile: optional PR patch acquisition, additional forge providers, restoration, dedicated search infrastructure, edit-history backfill, thread resolution state, and resumable multi-window staging are outside v0.1.0 scope.
