# Architectural decisions

## D-1: In-repository orphan `forge-history` branch

- **Decision:** Store archive history on an independent orphan branch `refs/heads/forge-history` inside the source Git repository (0-parent root, 1-parent linear chain). Require explicit `--acknowledge-disclosure` before creating a new root, and print disclosure and push-risk warnings before the first write even when the flag is supplied.
- **Rejected alternatives:**
  - Separate private bare Git store per source: breaks portability alongside source history and ordinary clones.
  - Custom `refs/forge/history` namespace: complicates ordinary browsing and cloning while still traveling on mirrors and `git bundle --all`.
- **Consequences:** Hypomnema never initiates publication, installs hooks, or edits push config. Users control sharing explicitly and receive read-only push-risk warnings.

## D-2: Complete, safely rendered Markdown conversation transcripts

- **Decision:** Generate complete, deterministically sanitized Markdown conversation transcripts in `README.md`, `issues/<N>/README.md`, and `pulls/<N>/README.md` while keeping canonical JSON as the single machine-readable representation.
- **Rationale and deviation:** Compact link-only navigation pages reduce tree size, but complete transcripts let readers inspect full discussions and inline threads offline using ordinary Git without opening dozens of JSON files.
- **Safeguards:** Sanitization strips bidi/control characters, escapes HTML, neutralizes remote and reference images, neutralizes reference link definitions, strips dangerous link schemes (including multi-line links), demotes ATX headings, sizes inline code-span backtick delimiters past embedded runs, auto-closes unclosed fences, and expands diff-hunk fences. Automated search targets `*.json`. Verification checks generated Markdown byte-for-byte.

## D-3: Go standard library only with embedded JSON Schema 2020-12

- **Decision:** Use Go standard library packages only. Embed JSON Schema 2020-12 files under `schemas/1/` and implement structural, relational, UTF-8, recursive duplicate-key, and additive-field checks directly in Go.
- **Rejected alternatives:** Third-party JSON Schema validators and embedded Git libraries (`go-git`, `libgit2`), which add external dependencies and weaken fidelity with installed Git hooks, ref backends, and config.
- **Consequences:** Small, auditable binary with fast builds and zero external dependency risk.

## D-4: Core PR schema projected from list fields

- **Decision:** Define the core `pull_request` schema from PR list fields without volatile detail-only fields (`merged`, `merged_by`, `mergeable`, `mergeable_state`, `rebaseable`, line/file stats). Preserve `merged_at`, nullable `head.repo`, and distinct `provider.issue_id`.
- **Rejected alternatives:** Requiring individual PR detail calls during full scans, which multiplies request cost and introduces volatile fields that trigger unnecessary commits.
- **Consequences:** List and detail projections share one canonical schema without opportunistic fields disappearing on refresh.

## D-5: Installed Git plumbing with strict environment isolation

- **Decision:** Write blobs with `git hash-object -w --no-filters --stdin-paths`, build trees bottom-up with depth-batched `git mktree -z --batch` reusing unchanged subtree OIDs, commit with `git commit-tree`, and publish via conditional `git update-ref --no-deref --stdin` with hostile-env rejection, allowlisted child env, prepared-state rechecks, and conservative recovery. Run lost-ack and post-commit ref checks with `context.WithoutCancel` plus a short timeout, preserve cancellation chains, and return an explicit committed/verified-unchanged/unverified outcome. Offline verification classifies divergent remote-tracking selection as `remotes_diverged` rather than an integrity failure.
- **Rejected alternatives:** Checkout/index/stash workflows (risk mutating user state), per-file `hash-object` calls (high startup overhead), auto-deleting `.lock` files, or disabling hooks (bypasses repository policy).
- **Consequences:** Source refs, `HEAD`, index, working tree, and config remain untouched. Named config hooks, filesystem hooks, and commit signing policies remain enforced.

## D-6: Concrete GitHub REST `2026-03-10` collector with HTTP-agnostic storage

- **Decision:** Implement GitHub.com collection directly in `internal/github` pinned to `X-GitHub-Api-Version: 2026-03-10` without premature multi-provider interfaces. Keep `internal/gitstore` and `internal/archive` strictly HTTP-agnostic.
- **Rejected alternatives:** Generic provider interfaces or plugin runtimes before a second provider exists (speculative indirection); GraphQL-first collection (nested pagination and HTTP 200 partial errors complicate atomic coverage).
- **Consequences:** Clear package boundaries with minimal abstraction and strict version/SSO checks.

## D-7: Pin `ExpectedParentOID` across long collection runs

- **Decision:** Add `ExpectedParentOID *string` to `gitstore.PublishOptions` so callers pin the parent commit OID loaded before network collection (`""` requires an uninitialized archive) and fail closed with `ErrConcurrentModification` if `refs/heads/forge-history` or remote tips advance mid-run.
- **Rejected alternatives:** Resolving `localTip` solely inside `Publish()` (allows a slower writer to commit a stale merged snapshot on top of a newer commit, silently reverting records and checkpoints).
- **Consequences:** Fixes an M1 optimistic-concurrency gap for long network crawls while keeping `nil` backward-compatible for single-shot offline imports.

## D-8: Fail-closed pagination truncation recovery and saturation guard

- **Decision:** Detect capped or truncated `updated`-ascending streams on terminal full pages, HTTP `422` limits, and cap thresholds using a descending probe. Recover with overlapping intra-run `since` windows kept separate from the durable `run.start` checkpoint, and fail closed with `ErrSaturatedTimestamp` when a continuation makes no timestamp or ID progress rather than advancing `+1s`.
- **Rejected alternatives:** Following `Link rel="next"` blindly until absent (misses months of comments at the 300-page ceiling); advancing `since` by `+1` second on equal-timestamp saturation (silently drops records sharing that second).
- **Consequences:** Recoverable pagination caps succeed honestly with `recovered_gaps`, while irreconcilable saturation stops without advancing tips or checkpoints.

## D-9: Independent stream checkpoints, affected-parent refresh, and retention-first reconciliation

- **Decision:** Maintain independent per-family checkpoints advanced to `run.start` with overlap (default `300s`). On incremental sync, refresh affected PRs and their reviews while leaving untouched reviews explicitly marked partial. On `sync --full`, revisit all PR reviews, probe absent records (`410` issue deletion, `301` transfer provenance without importing destination, `404` `probe_unavailable`, label `absent_in_full_scan`), retain prior bytes on uncertainty, and clear `unconfirmed` entries on re-observation.
- **Rejected alternatives:** Parent `updated_at` as a universal child cursor (no guarantee that review edits or dismissals bump PR timestamps); deleting absent records after HTTP 200 (fails under mutable offset pagination and silent access loss); treating `404` or generic `410` as deletion.
- **Consequences:** Quiet deltas stay lightweight (~7 API calls) while full reconciliation converges safely without erasing history.

## D-10: Fail closed on non-array pages, timestamp ties, feature transitions, and incomplete repairs

- **Decision:** Require JSON array pages for list and probe responses; verify all records at a capped boundary timestamp or fail closed; backfill families when repository features become enabled and abort on mid-run feature changes with `ErrFeatureFlagsChanged`; route absent archived PRs through parent probes instead of required review scans; recount and verify per-parent comment repairs; reuse updated-stream cap detection during catch-up; surface origin lookup errors with `--repo` unless `--allow-source-mismatch` overrides them; and honor explicit `--overlap-seconds 0` in manifests.
- **Rejected alternatives:** Treating HTTP 200 `null` as empty data, trusting the newest descending tie at capped timestamps, silently advancing checkpoints after incomplete per-parent repairs, treating catch-up as an uncapped simple page chain, and silently replacing explicit zero overlap with the default.
- **Consequences:** Ambiguous provider responses stop without publishing or advancing checkpoints; confirmed boundary ties and feature transitions recover on the next run with honest coverage metadata.

## D-11: Account for exclusive `since` boundaries and validate point refreshes

- **Decision:** Query boundary verification one representable second before the target timestamp and compare exact timestamps while reading all verification pages; do the same for explicit zero-overlap syncs. When pull enumeration is excluded, scan reviews for every known PR. Per-parent comment-count refreshes require matching parent identity and a present nonnegative `comments` field before reducing the expected count.
- **Rejected alternatives:** Querying `since=<boundary>` under the documented exclusive filter, skipping known PR reviews when pulls are excluded, and accepting `null` or incomplete point responses as zero comments.
- **Consequences:** Equal-timestamp boundary records and zero-overlap updates are not dropped, excluded pull enumeration preserves review coverage, and malformed point responses remain fail-closed.

## D-12: Reproducible stdlib-only release packaging and cross-platform env isolation

- **Decision:** Package five cross-platform targets (`darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`, `windows/amd64`) using a stdlib-only Go script (`scripts/build-release.go`) with `CGO_ENABLED=0`, `-trimpath`, `-buildvcs=false`, fixed epoch timestamps (`1970-01-01` tar, DOS floor `1980-01-01` zip), normalized modes, portable gzip headers, validated release version characters, and sorted `SHA256SUMS`. Apply case-insensitive environment key validation/allowlisting on Windows, strip `\r\n` on Git plumbing outputs, and pass forward-slash paths to `hash-object --stdin-paths`.
- **Rejected alternatives:** External release-bundling tools (extra supply-chain dependencies beyond stdlib Go) and case-sensitive Windows env checks (risks missing lowercase `git_dir` or stripping `Path`/`Temp`/`UserProfile`).
- **Consequences:** Repeated builds on the same toolchain and commit produce identical `SHA256SUMS`, and Windows builds handle Git plumbing and hostile env vars consistently with Unix platforms.

## D-13: Two-endpoint REST timeline corroboration for stale GitHub comment counters

- **Decision:** When a parent's refreshed REST `comments` count exceeds the collected count after a non-capped `GET /issues/{N}/comments` repair, paginate `GET /issues/{N}/timeline` (still REST `2026-03-10`). If `/timeline` fails, terminates on a full page, or exposes any `"commented"` event ID absent from collected comments, fail closed with `ErrPaginationTruncated`. Only when both `/comments` and `/timeline` complete below `per_page` with no missing comment ID may collection succeed, explicitly recording `provider_comment_count_discrepancy` in `manifest.limitations` (carried across incremental syncs and cleared on a clean full sync).
- **Rejected alternatives:** Always failing closed on any REST `comments` counter mismatch (blocks real repositories with stale denormalized counters such as `cli/go-gh#2`, where REST `/comments`, `/timeline`, GraphQL `comments.totalCount`, and the web UI all show `0`); trusting `GET /issues/{N}/comments` alone without independent corroboration (would mask silent omissions); introducing a GraphQL fallback (against D-6).
- **Consequences:** Real repositories with stale GitHub counters archive cleanly with honest limitation reporting while genuine omissions and capped pages remain fail-closed.

## D-14: Homebrew builds from tagged source

- **Decision**. Publish Hypomnema in the existing Homebrew tap as a Go source formula with a checksum for the release source tarball.
- **Rationale**. This follows the tap's packaging workflow and lets tap CI build and test the same version on macOS and Linux.
- **Consequences**. Publish the release tag before finalizing the formula checksum. GitHub Releases also provide prebuilt binaries, including Windows builds.

## D-15: Offline inventory by ref and repository identity

Explicit status compares local and cached tracking copies that share a branch name and the provider, instance, and repository ID. The inventory reports each tip independently. A branch name or slug can be reused by an unrelated repository, so neither is sufficient for comparison. Recording a shared inventory in an archive tree would couple independent histories. Status validates the manifest before reporting capture metadata. Full verification checks its references against the stored records.

## D-16: Explicit sibling branches for independent archive writes

- **Decision:** Use `--archive-name <name>` to select `refs/heads/forge-history-<name>` for `archive` and `sync`. The selection governs local and tracking checks, push warnings, snapshot loading, and the ref update. Read-only verification accepts a named archive-only checkout.
- **Rationale:** Replacement repositories and mirrors can reuse pull request numbers. Independent v1 histories preserve both sets of records and capture state. The repository ID in the manifest keeps each history bound to one source.
- **Alternatives considered:** Automatic selection from the remote can change the write destination after a URL change. Nesting branches under `forge-history/` conflicts with the default Git ref. A new archive layout would require reader changes.

## D-17: Verify archive migrations against a saved inventory

Record the intended refs, repository identities, and tip OIDs outside the archive before a move. Compare those entries after cloning or restoring an explicit-ref bundle. A valid archive tip can prove its own integrity, while a saved inventory also detects omitted histories. Keep each v1 history independent and use manual Git operations to transfer it.

## D-18: Guard writes against shared Jujutsu repository risk

- **Decision:** Assess selected archive refs for Jujutsu sharing markers without invoking `jj`: inspect Git worktree roots and linked worktrees for `.jj` and bounded `.jj/repo/store/git_target` resolution. Accept a marker target only when Git recognizes it as a repository and compare directories by filesystem identity. Report markers, blocking uncertainty, selected ref, tip or absence, cached tracking peers, exposure, limitations, and a state digest in status output and additive JSON. Pin selected ref presence and tip OID, markers, and cached peers through publication, including symbolic tracking-ref checks. Require `--acknowledge-shared-repo-risk <full-ref>` for shared or ambiguous markers before network collection or object writes, and recheck the pinned state after `prepare: ok` before `commit`.
- **Rejected alternatives:** Invoking `jj` or persisting consent/config; accepting any directory as a marker target; comparing directory paths by spelling; pinning only the effective parent OID; treating an acknowledgment as overriding ownership, ancestry, origin, symbolic-ref, checkout, lock, hook, stale-parent, or validation failures; treating absent markers as proof of isolation.
- **Consequences:** Plain Git remains sufficient and Jujutsu optional. Stale foreign markers are reported without blocking, ambiguous/dangling or unrecognized targets and inaccessible linked worktrees fail closed, and marker fixtures do not establish Jujutsu compatibility. Behavioral Jujutsu tests require explicit authorization and isolated synthetic repositories.

## D-19: Recover exact archive refs with per-ref backups and fail-closed comparison

- **Decision:** Document and exercise recovery that saves each intended full ref name, origin identity, and tip OID independently, creates per-selected-ref Git bundles, simulates lost or moved names in disposable repositories, and restores into fresh repositories by exact ref. Before fetching into a destination name, check both `git rev-parse --verify <ref>` and `git symbolic-ref -q <ref>` fail so a dangling symbolic ref cannot pass as absent. Compare restored tips and transcripts against the saved inventory; stop on mismatches and preserve conflicting destination copies rather than force-updating them.
- **Alternatives considered:** Relying only on a multi-ref bundle and clone; trusting `rev-parse --verify` alone to prove a name unused; force-pushing or overwriting conflicts; treating one successful branch verification as proof for sibling archive histories.
- **Consequences:** Operators can distinguish missing, moved, dangling symbolic, and conflicting refs, recover exact tips and transcripts, and keep conflicting copies for review. Recovery remains manual Git operations with the full reachable-history disclosure risk reviewed before publication.

## D-20: Compare observations within one archive history

Match items and discussion records by kind and native ID within the selected history. Display numbers can identify different records across archives. Reject inconsistent parent identities and use IDs for label and milestone assignments.

Incremental scans can retain records they never revisited. A comparison of timestamps or Git paths would mix capture activity with discussion edits. Compare stored fields directly, keep coverage and unconfirmed paths separate, and describe absent records as missing. A pair of snapshots cannot establish the sequence of intervening events.
