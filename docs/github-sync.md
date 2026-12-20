# GitHub collector and sync

Hypomnema collects data through the GitHub.com REST API and records what each scan covered. This guide explains how the collector handles changes and retains previously archived records.

## Source binding and authentication

- Pins every request to `X-GitHub-Api-Version: 2026-03-10` and `Accept: application/vnd.github+json`. Fails closed if `X-GitHub-Api-Version-Selected` differs from `2026-03-10` or if `X-GitHub-SSO` signals partial results.
- Production CLI requests always target `https://api.github.com` with no flag or environment override.
- Source resolution checks `--remote` or `--repo` (mutually exclusive), defaulting to `origin` (or the prior manifest slug when `origin` is absent during sync). Supported remote URLs: HTTPS, `ssh://git@github.com`, and SCP `git@github.com:owner/repo[.git]`.
- When `--repo` differs from `origin` (and is not an alias recorded in the manifest), collection stops unless `--allow-source-mismatch` is passed. Origin lookup or parsing failures such as multiple fetch URLs also stop unless `--allow-source-mismatch` is passed; an absent `origin` still permits explicit `--repo` selection.
- Read-only tokens load from `--token-file`, else `HYPOMNEMA_GITHUB_TOKEN`, `GITHUB_TOKEN`, or `GH_TOKEN`. Missing credentials use anonymous access. Tokens are scrubbed from diagnostics, never sent to Git subprocesses, and never forwarded on redirects (`CheckRedirect` returns `http.ErrUseLastResponse`).

## Record collection

Initial capture (`git forge archive --acknowledge-disclosure`) runs preflight and postflight `GET /repos/{owner}/{repo}` checks around full enumeration:

- **Labels and milestones:** `/labels` and `/milestones?state=all` (always full-listed; no documented `since` filter).
- **Issues and PR markers:** `/issues?state=all&sort=updated&direction=asc` (never skipped when `has_issues=false`, because GitHub still exposes PR markers and ordinary PR comments on that endpoint).
- **Pull requests:** Paginated `/pulls?state=all` summaries projected into the core v1 schema (omitting volatile detail-only keys such as `merged`, `merged_by`, `mergeable`, `mergeable_state`, `rebaseable`, and diff stats). Cross-checked against `/issues` PR markers with selective `GET /pulls/{N}` or `GET /issues/{N}` hydration for discrepancies.
- **Ordinary and inline comments:** `/issues/comments` and `/pulls/comments` ordered `sort=updated&direction=asc`. Ordinary comments on PRs store `parent.kind = "pull_request"` and `parent.id = PullRequest.ID` (not `provider.issue_id`). Per-parent comment counts cross-check and repair mutable offset omissions via `/issues/{N}/comments`. Missing inline reply targets are recovered via `/pulls/{N}/comments`.
- **Reviews:** `/pulls/{N}/reviews` enumerated per PR. Private `PENDING` reviews, inline comments attached to `PENDING` reviews, and replies to filtered comments are excluded before validation.
- **Patches:** Excluded under the metadata-only profile (`patches.mode = "excluded"`, `exclusion_reason = "metadata_only_profile"`).

## Pagination, truncation recovery, and rate limits

- Follows server `Link` `rel="next"` headers verbatim (supporting `/repositories/<id>/...`, `/repos/<slug>/...`, aliases, and cursor query parameters such as `after=`), enforcing same-origin scope, traversal rejection, and cycle detection.
- Requires JSON array pages for every list and descending-probe response; `null` or object bodies fail closed. Detects truncated or capped `updated`-ascending streams on HTTP `422`, terminal full pages without `Link rel="next"`, or page-count thresholds (`300`). Probes newest activity via `sort=updated&direction=desc&per_page=1`, then verifies all records sharing the boundary timestamp because descending ties are unordered and `since` is exclusive; verification queries one second before the boundary, checks the target timestamp, and fails closed on capped or ambiguous pages with `ErrSaturatedTimestamp`. Explicit zero-overlap incremental syncs query one second before the checkpoint for the same boundary reason.
- Recovers confirmed tails with overlapping intra-run `since` windows (`maxUpdatedAt - 5s`), kept strictly separate from the durable `run.start` checkpoint. Deduplicates by native ID, resolves same-timestamp conflicts via point lookup, and rejects timestamp regressions.
- Fails closed with `ErrSaturatedTimestamp` if a continuation window makes no timestamp or ID progress. Hypomnema never advances `since` by `+1s` to escape an equal-timestamp bucket.
- Multi-page full runs execute a bounded catch-up pass from `run.start - overlap` before finalizing reviews. Catch-up reuses the same updated-stream pagination, truncation probes, and fail-closed checks as the main scan.
- Per-parent comment repair recounts distinct comments after fetching `/issues/{N}/comments`, refreshes the expected count from the parent when a deficit remains, and fails closed if the deficit persists — except when `/issues/{N}/comments` finished below `per_page` and a complete, non-capped `GET /issues/{N}/timeline` corroborates that no visible `"commented"` event is missing (recording `provider_comment_count_discrepancy` in `manifest.limitations`, cleared on a clean full scan). A refresh only reduces the expected count when the point response identifies the expected parent and supplies a present nonnegative `comments` field. Explicit `--overlap-seconds 0` is recorded as `0`; an omitted flag uses the `300s` default.
- Distinguishes permission `403` (`ErrForbidden`, never retried) from primary/secondary throttling (`429`, `X-RateLimit-Remaining: 0`, `Retry-After`, or rate-limit message). Honors reset windows and bounded exponential backoff with cancellation support and progress reporting.
- Every successful `2xx` API response runs `archive.ValidateJSONStrict` exactly once inside `Client.getJSON`; DTO and array-page decoders reuse a single-value `json.NewDecoder` (`UseNumber()` + trailing-token check) helper (`decodeValidatedJSON`).
- Fails closed with `ErrConflictingRecord` if stream conflict resolution returns an item whose native ID does not match the conflicting record ID.
- `ClientOptions.MaxResponseBodyLen` configures the defensive response size cap (default `64 MiB`), which aborts without retry when exceeded.
- Emits redacted per-phase progress events (`repo`, `labels`, `milestones`, `issues`, `pulls`, `issue_comments`, `review_comments`, `catch_up`, `reviews`, `reconcile`) on `stderr` unless `--quiet` or `--json` is set.

## Incremental sync and full reconciliation

- **Independent checkpoints:** Each family tracks its own `mode`, `from`, `checkpoint`, `last_full`, `pages`, `seen`, `stored`, and `recovered_gaps`. Incremental runs advance stream checkpoints to server-derived `run.start` (never completion time or max observed timestamp) and query from `checkpoint - overlap_seconds` (default `300s`).
- **Quiet delta cost:** Two repository checks, labels, milestones, and three single-page streams require roughly 7 API calls when nothing changed.
- **Affected-parent refresh:** Incremental sync unions PR numbers from `/issues`, `/issues/comments`, and `/pulls/comments` deltas, hydrates those PRs via `GET /pulls/{N}`, and scans their reviews. Untouched PR reviews remain honestly marked `mode: "affected_parents"` with limitation `partial_review_coverage_since_last_full`.
- **Full reconciliation (`git forge sync --full`):** Revisits all PR reviews for PRs observed in the current full scan, or all known PRs when `pulls` is explicitly excluded (capturing review edits/dismissals that do not bump parent timestamps; absent archived PRs are routed through `probePull`, which scans reviews on recovery), and probes every previously archived record absent from the full scan:
  - Issue `410 Gone` (with `has_issues=true`, confirmed repository read access, and a deletion response message) records `unconfirmed` with reason `provider_deleted_410` while retaining prior bytes. Generic `410` or `410` when Issues are disabled records `probe_unavailable` and cannot suppress `ErrFeatureDisabled`.
  - Issue/PR `301 Moved Permanently` records `unconfirmed` with reason `transferred` and redacted destination provenance without importing the destination repository.
  - `404 Not Found` (or `410` on non-issue endpoints) records `probe_unavailable`.
  - Absent labels (no by-ID lookup endpoint) record `absent_in_full_scan`.
  - Transport, `401`, `403`, or `5xx` errors abort the run and leave tip, records, and checkpoints unchanged.
  - Previously unconfirmed records keep their original `since` and `last_seen` timestamps until re-observed, when their `unconfirmed` entries are cleared.
- **Access, rename, transfer, and newly enabled families:**
  - `authenticated -> anonymous` downgrade fails closed (`ErrAccessDowngraded`).
  - `anonymous`/`fixture -> authenticated` upgrade auto-promotes to a full scan.
  - Newly enabled or previously `excluded` families automatically trigger full backfill.
  - Same-`repository_id` slug rename records the previous slug in `origin.aliases`.
  - `owner_id` or `visibility` change pauses for `--allow-owner-change`.
  - Same slug with a different `repository_id` hard-stops (`ErrOriginMismatch`).
  - Feature-flag flip (`has_issues` or `has_pull_requests` `true -> false`) promotes to full reconciliation and fails closed (`ErrFeatureDisabled`) if records vanish without confirmed deletion or transfer. `false -> true` enablement backfills the affected families, and any preflight/postflight feature-flag difference aborts with `ErrFeatureFlagsChanged` so the next run observes the transition.
- **Optimistic concurrency:** `archive` pins `ExpectedParentOID = ""` and `sync` pins the loaded commit OID before network collection, so any concurrent writer advancing `refs/heads/forge-history` mid-crawl causes publication to fail closed with `ErrConcurrentModification`.

Before a fork detaches or a repository moves, reconcile each still-accessible GitHub.com source and review its coverage. Use the [migration procedure](user-guide.md#migration-and-offline-recovery) to decide which archive to continue and verify the transferred histories. Hypomnema can read existing archives offline after a move to another provider. Its collector remains scoped to GitHub.com.

## Remaining limitations

- GitHub REST offers no shared snapshot token across endpoints (`non_atomic_remote_scan`).
- Edit history backfill and GraphQL review thread resolution are not captured (`no_edit_backfill`, `no_thread_resolution`).
- Incremental deltas do not revisit untouched PR reviews until `git forge sync --full` runs (`partial_review_coverage_since_last_full`).
- The collector omits full pull request patches, restoration to a live forge, and resumable multi-window staging. Inline review comments can include diff hunks.
