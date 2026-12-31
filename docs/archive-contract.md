# Archive format v1

This document defines the canonical on-disk structure, validation rules, coverage semantics, and generated Markdown contract stored on each archive branch. The default is `refs/heads/forge-history`.

Each explicitly selected `refs/heads/forge-history-<name>` branch uses the same v1 tree layout. Its manifest binds the history to one provider, instance, and repository ID. Record paths and pull request numbers are relative to that tree. Repository aliases, access, coverage, checkpoints, and uncertainty belong to that history.

## Tree layout

Every archive snapshot contains only regular Git blobs (`100644`):

```text
README.md
manifest.json
schemas/1/manifest.json
schemas/1/record.json
labels/<label_id>.json
milestones/<milestone_id>.json
issues/<number>/record.json
issues/<number>/README.md
issues/<number>/comments/<comment_id>.json
pulls/<number>/record.json
pulls/<number>/README.md
pulls/<number>/comments/<comment_id>.json
pulls/<number>/reviews/<review_id>.json
pulls/<number>/review-comments/<comment_id>.json
pulls/<number>/change.patch        (optional)
```

Display numbers (`issues/<number>`, `pulls/<number>`) make offline browsing readable. Immutable native IDs name child records and prevent collisions on renames.

## Canonical serialization and strict JSON decoding

- UTF-8, LF line endings, 2-space indentation, HTML escaping disabled (`SetEscapeHTML(false)`), single trailing newline.
- Native provider IDs are encoded as decimal or opaque ASCII strings (`^[A-Za-z0-9_-]{1,128}$`), never JSON numbers.
- Explicit nullable fields (`author`, `body`, `description`, `state_reason`, `milestone_id`, `active_lock_reason`, `closed_at`, `merged_at`, `merge_commit_sha`, `due_on`, `head.repo`, review and inline anchor fields) are always emitted so missing, `null`, and `""` stay distinct.
- Strict decoding rejects invalid UTF-8, duplicate object keys at every nesting depth, trailing tokens, and type mismatches.
- Embedded JSON Schema 2020-12 files live under `schemas/1/manifest.json` and `schemas/1/record.json` and are checked byte-for-byte during verification. The validator never fetches remote schema URLs.

## Additive v1 field preservation

- Unknown top-level JSON fields on v1 manifests and records are captured on decode and preserved deterministically in sorted order on rewrite.
- `CheckTreeAdditivePreservation` compares top-level and nested objects recursively and fails closed if rewriting a manifest or record would drop any unknown additive field from the previous tip.
- Strict decoding rejects lone UTF-16 surrogate escapes (`\uD800`–`\uDFFF`), case-insensitive collisions with known schema keys, omitted required fields, and `null` on non-nullable fields.
- Unsupported `format_version` values fail closed with `ErrUnsupportedVersion`.

## Identities and record families

- `origin` binds the archive to `provider`, lowercase `instance`, `repository_id`, `owner_id`, `slug`, optional `aliases`, and `visibility`.
- Record kinds: `label`, `milestone`, `issue`, `pull_request`, `issue_comment`, `review`, `review_comment`.
- Core `pull_request` fields follow the PR list projection. Volatile detail-only fields (`merged`, `merged_by`, `mergeable`, `mergeable_state`, `rebaseable`, line/file stats) are omitted.
- `pull_request.provider.issue_id` stores GitHub's separate issue-table native ID for the PR and must be unique across all issues and PRs.
- `pull_request.head.repo` allows `null` for unavailable or deleted forks.
- `review.state` permits `APPROVED`, `CHANGES_REQUESTED`, `COMMENTED`, and `DISMISSED`. Private `PENDING` reviews are rejected.
- `review_comment` keeps current and original anchors (`line`, `original_line`, `commit_id`, `original_commit_id`, `diff_hunk`, `side`, `position`, `original_position`).

## Intentional omissions

Metadata records omit volatile avatar URLs, permission blocks, transient mergeability computations, request headers, credentials, and signed download URLs. Bodies may still contain user-posted secrets and must be treated as sensitive untrusted input.

## Manifest, coverage, and completeness

`manifest.json` deliberately omits any global `complete: true` boolean. Integrity and completeness are separate properties.

Required coverage keys: `issues`, `pulls`, `issue_comments`, `reviews`, `review_comments`, `labels`, `milestones`, `patches`.

- **Observation window:** `run.mode` (`full` or `incremental`), RFC3339 UTC `run.start` and `run.end` (`end >= start`), and `run.overlap_seconds >= 0`.
- **Independent checkpoints:** Each family records its own `mode` (`full`, `since`, `affected_parents`, `excluded`), `from`, `checkpoint`, `last_full`, `pages`, `seen`, `stored`, `parents_scanned`, `scanned_parent_numbers`, `known_parents`, `recovered_gaps`, and `exclusion_reason`.
  - Non-excluded checkpoints must satisfy `checkpoint <= run.start`.
  - `mode: "since"` requires both `from` and `checkpoint`.
  - `mode: "excluded"` requires `checkpoint: null` and a non-empty `exclusion_reason`.
  - `run.mode: "full"` requires every non-excluded family to have `mode: "full"` and non-nil `last_full`.
  - `stored` must equal the exact number of stored records (or patch blobs) in the snapshot.
- **Unconfirmed records:** Absent records are retained rather than deleted and listed under `unconfirmed` with `path`, `since`, `last_seen`, `reason` (`absent_in_full_scan`, `probe_unavailable`, `provider_deleted_410`, `transferred`), and `evidence`.
  - Delta runs never mark untouched records unconfirmed.
  - Full reconciliation preserves original `since`/`last_seen` timestamps when retaining already-unconfirmed records, upgrades `absent_in_full_scan` to more specific probe findings (`provider_deleted_410`, `transferred`, `probe_unavailable`), and removes entries upon re-observation.
- **Metadata-only patch preservation:** When refreshing a pull request that already holds a `change.patch` artifact, existing patch bytes and metadata are retained and `provider.patch.state` flips to `stale` whenever `base.sha` or `head.sha` changes.
- **Partial review coverage limitation:** Incremental runs that scan only affected PR reviews add `partial_review_coverage_since_last_full` to `limitations` until the next full reconciliation.
- **Provider comment count discrepancy:** When a parent's refreshed REST `comments` count exceeds collected comments and both non-capped `/issues/{N}/comments` and `/issues/{N}/timeline` corroborate no missing `"commented"` event ID, `provider_comment_count_discrepancy` is recorded in `limitations` until a clean full reconciliation of `issue_comments`.

Offline inventory uses the provider, instance, and repository ID in each tip's manifest. Two archives can have the same slug and refer to different repositories. Visibility, run, and coverage describe the observations recorded at that tip. Status validates the manifest, including the timestamps, reason, evidence, and unique paths of its unconfirmed entries. Verify also checks that each path resolves to a stored record. The inventory is a CLI report outside the v1 tree. Full verification also supports a checkout that contains only the named archive branch. Each ref describes one history. To verify that a transfer carried every intended history, compare the restored inventory against the [inventory saved before transfer](user-guide.md#migration-and-offline-recovery).

## Shared Jujutsu repository report

Single-archive status and the `status --all --json` inventory include an additive `shared_repository` report for the selected ref. It records the selected full ref, tip OID or absence, cached tracking archive peers, `.jj` markers found at Git worktree roots, uncertainty, limitations, exposure (`shared`, `unknown`, or `none_detected`), whether acknowledgment is required, and a deterministic state digest. This report is a CLI diagnostic outside the v1 archive tree; it does not change canonical JSON, schema files, record paths, or transcript rendering. A missing marker is reported only as `none_detected` plus the separate-workspace limitation, never as proof of isolation. The acknowledgment flag for writes is operation- and ref-scoped and is never stored in archive history.

`Snapshot.Validate()` enforces:

- Global `(kind, id)` uniqueness.
- Disjoint issue and PR display numbers (shared number space).
- Unique `pull_request.provider.issue_id` across all issues and PRs.
- Valid parent resolution (matching `kind`, `number`, and `id`).
- Valid `label_ids` and `milestone_id` references.
- `review_comment.review_id` belongs to the same PR.
- `review_comment.in_reply_to_id` resolves on the same PR, is not self, and is acyclic.
- `unconfirmed[].path` resolves to an existing canonical record in the snapshot.
- Bidirectional patch verification (`pulls/<N>/change.patch` bytes match `byte_length` and `sha256` on `provider.patch`).

## Snapshot comparison report

`git forge diff --json` writes one object to standard output. Report version `1` is independent of the archive format. The command stores nothing in the tree.

| Field | Meaning |
| --- | --- |
| `version` | Integer report version |
| `ref`, `provider`, `instance`, `repository_id` | Selected full Git ref and repository identity |
| `from`, `to` | Endpoint objects in comparison order. Only `from` can be `null`, for the implicit empty baseline |
| `summary` | Counts of `added`, `changed` and `missing` issues and pull requests after filtering. Each item counts once, including when only its discussion changed |
| `items` | Issues followed by pull requests, sorted by number then native ID within each kind. An empty comparison returns `[]` |

Each endpoint contains the full commit `oid`, run `mode`, `coverage` mapping family to mode, `unconfirmed` mapping retained record path to reason, and the `limitations` array. These describe the whole capture even when an item filter applies. A change to coverage or uncertainty alone leaves `items` empty.

Each item has `kind` (`issue` or `pull_request`), string `id`, `number`, `title`, `state` and `change`. State is `open`, `closed` or `merged` (a PR with non-null `merged_at`). The values come from the second snapshot unless the item is missing. Both items and discussion records use `added` for presence only in the second snapshot, `missing` for presence only in the first, and `changed` for differences in matching records or their discussions.

Optional fields appear only for observed differences.

- `previous_number` and `previous_state` give the former values. `title_changed` and `body_changed` are true for edits. Body comparison distinguishes `null` from an empty string.
- `labels_added` and `labels_removed` contain `{id, name}` objects sorted by string ID. `milestone` has `before` and `after`, each `null` or an `{id, name}` object using the milestone title. A rename alone leaves assignments unchanged.
- `discussion` lists differing child records, sorted by `kind` (`issue_comment`, `review`, `review_comment`) then string `id`. Each has `kind`, `id` and `change`. Reviews include `state` and can include `previous_state` and `commit_changed`. Inline comments can include `anchor_changed` for changes to coordinates, commits, path, hunk or thread links. All three kinds can include `body_changed`.

The report omits body text, hunks and patches. It compares stored values only. Timestamps, generated Markdown, unknown additive fields and capture metadata do not count as edits.

## Generated Markdown contract

Canonical JSON remains the single machine-readable source of truth. Generated Markdown files (`README.md`, `issues/<N>/README.md`, `pulls/<N>/README.md`) render **complete, deterministic, safely escaped conversation transcripts** for offline reading:

- `issues/<N>/README.md`: metadata, links, unconfirmed indicator, safely rendered body, and chronological conversation transcript of every comment (including `updated` timestamp when edited) with canonical JSON links.
- `pulls/<N>/README.md`: metadata (including PR ID, `provider.issue_id`, nullable `head.repo`, draft, `merged_at`, `merge_commit_sha`, patch status), chronological conversation (comments and submitted reviews with dispositions and `updated` timestamps when edited), and grouped inline review threads with anchors, safe diff hunks, `review_id`, `in_reply_to_id` links, `updated` timestamps, and unconfirmed indicators.
- `README.md`: untrusted-content notice, origin summary, coverage table (including `parents_scanned/known_parents` ratio when present), unconfirmed records, limitations, labels/milestones/issues/PRs catalog indexes, and offline plain-Git inspection recipes targeting `*.json` and history logs.

All archived prose is treated as untrusted input:

- Strips NUL, C0 controls (preserving `\n` and `\t` in bodies), C1 controls (`U+007F`–`U+009F`), and Unicode bidi overrides/isolates (`U+202A`–`U+202E`, `U+2066`–`U+2069`, `U+061C`, `U+200E`, `U+200F`).
- Escapes `<` and `>` outside fenced code blocks (neutralizing raw HTML, scripts, comments, and autolinks).
- Uses a bracket-balanced scanner to replace inline images (`![alt](url)`) and reference images (`![alt][ref]`) with inert omitted markers, including images nested inside links or with nested brackets in alt text.
- Neutralizes reference-style link/image definitions (`[ref]: ...`) and ATX/Setext headings inside top-level, blockquote, and list containers, expanding leading indentation tabs per CommonMark tab stops before matching.
- Strips dangerous link schemes (`javascript:`, `vbscript:`, `data:`, `file:`) after decoding HTML character references and backslash escapes, ignoring embedded whitespace/control characters, including links and images wrapped across lines with balanced parentheses in destinations.
- Uses dynamically sized backtick delimiters and CommonMark padding for generated inline code spans (logins, branch labels, SHAs, paths, aliases), stripping controls/bidi first so embedded backticks cannot break out into emphasis or links.
- Auto-closes unclosed fenced code blocks at EOF and expands diff-hunk backtick fences past any embedded backtick run.
- Verification checks all generated Markdown files byte-for-byte.
