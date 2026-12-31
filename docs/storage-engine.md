# Git storage engine

This document describes how Hypomnema stores, updates, verifies, and inspects archive branches using installed Git plumbing commands.

## Storage model

- Each archive lives on an independent orphan branch inside the source repository. The default ref is `refs/heads/forge-history`.
- `archive` and `sync` accept `--archive-name <name>` to target `refs/heads/forge-history-<name>`. Names have 1–63 lowercase ASCII letters or digits, with single hyphens between groups. The name comes only from the command line.
- Its root commit has zero parents. Every subsequent commit has exactly one parent on the archive chain.
- Storage code never touches source refs, `HEAD`, working tree files, `.git/index`, `.git/config`, or hooks.
- Storage code never runs `git push`, `git fetch`, `git gc`, `git prune`, or deletes `.lock` files.

## Subprocess and environment isolation

- Every Git call uses explicit argv with no shell.
- Requires Git 2.36 or newer.
- Fails closed before repository discovery if any of these inherited variables is set: `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`, `GIT_INDEX_FILE`, `GIT_NAMESPACE`, `GIT_QUARANTINE_PATH`, `GIT_GRAFT_FILE`, `GIT_SHALLOW_FILE`, `GIT_REPLACE_REF_BASE`, `GIT_CONFIG`, `GIT_CONFIG_PARAMETERS`, `GIT_CONFIG_COUNT`, `GIT_CONFIG_GLOBAL`, `GIT_CONFIG_SYSTEM`, `GIT_CONFIG_NOSYSTEM`, `GIT_TEMPLATE_DIR`.
- `GIT_EXEC_PATH` is allowed only when it matches the clean installed `git --exec-path` (supports `git forge` subcommand dispatch while rejecting redirects).
- Child processes receive an allowlisted environment (`PATH`, `HOME`, `USER`, `LOGNAME`, `TMPDIR`, `LANG`, `LC_ALL`, `LC_CTYPE`, `TERM`, `TZ`, `SYSTEMROOT`, plus Windows essentials `USERPROFILE`, `HOMEDRIVE`, `HOMEPATH`, `TEMP`, `TMP`, `COMSPEC`, `WINDIR`). Env key checks are case-insensitive on Windows. All `GIT_*` overrides and tokens such as `GITHUB_TOKEN` are stripped.
- Archive plumbing passes `--no-replace-objects --git-dir=<CommonDir>`. Git 2.45 and later also receive `--no-lazy-fetch`. On older Git, an empty child `GIT_ALLOW_PROTOCOL` blocks all Git transports, including fetches triggered by missing objects and Git transports invoked by hooks. Output lines trim `\r\n`, and `hash-object --stdin-paths` paths are normalized with forward slashes for cross-platform compatibility.
- Archive commits and reflog entries use explicit archive identity (`Hypomnema Archive <hypomnema-archive@localhost>`) and respect repository signing policy (never passing `--no-gpg-sign`).

## Branch ownership and origin guards

Before writing, `Publish` verifies:

- The selected archive ref is direct and has no descendant refs in its namespace.
- Neither main/bare `HEAD` nor any linked worktree `HEAD` (including unborn `HEAD`) targets the selected archive ref.
- Existing local or remote-tracking archive tips form a single-parent linear chain with one 0-parent orphan root, carry valid `manifest.json` at both root and tip, and share no ancestry with source `HEAD`.
- Origin `provider`, `instance`, and `repository_id` match the previous tip. Slug changes require the old slug in `aliases`. Changes to `owner_id` or `visibility` pause until `--allow-owner-change` is supplied.
- Unknown additive v1 fields present in the previous tip are preserved or the write fails closed.
- **Optimistic parent pinning (`ExpectedParentOID`):** Callers performing long network crawls pin the commit OID loaded before collection (`""` requires an uninitialized archive with no local or remote-tracking tips). If another writer advances the selected archive or introduces a matching remote-tracking archive mid-run, `Publish` fails closed with `ErrConcurrentModification` before creating a commit instead of silently overwriting newer records or checkpoints.
- **Helper queries:** `RemoteURL` resolves a single unambiguous configured fetch URL without contacting the network. `LoadSnapshot` reads and strictly validates the selected archive snapshot offline.

## Shared Jujutsu repository guard

Git and Jujutsu can share the same repository. Jujutsu bookmark operations (`import`, `export`), `forget`, `abandon`, and history rewrites can move or remove `refs/heads/forge-history` or a named archive ref. Hypomnema cannot lock a Git ref against another tool after publication, so write commands assess shared-repository risk for the selected ref and require explicit acknowledgment before writes.

`AssessSharedRepository` runs offline and never invokes `jj`. It enumerates main and linked Git worktree roots with `git worktree list --porcelain -z` and checks each root for a `.jj` marker:

- A `.jj` directory with `.jj/repo/store/git_target` whose target is recognized by Git as a repository and whose owning common directory is this repository's common directory (by filesystem identity, including case-insensitive directory aliases; a target naming a linked worktree's `.git` file resolves through its administrative directory) is reported as a `shared` marker.
- A `.jj` file or symbolic link, missing/empty/unreadable `git_target`, unresolved or dangling target, a target Git does not recognize as a repository, a Git directory whose owning common directory cannot be resolved, oversized marker file, or an inaccessible linked worktree is reported as `ambiguous` or `uncertainty`.
- A `git_target` pointing to a different existing Git repository is reported as a stale `foreign` marker and does not block by itself.
- Absent markers never certify isolation: separate Jujutsu workspaces can share the Git repository without a marker at any Git worktree root. Every report includes this limitation.

The report lists the selected full ref, its tip OID or absence, cached remote-tracking archive peers, markers, uncertainty, exposure (`shared`, `unknown`, or `none_detected`), and a deterministic state digest. The digest pins selected ref presence and tip OID as well as markers and cached peers. `git forge status` and `status --all` include this report in human output and additive JSON (`shared_repository`).

`archive`, `sync`, and `snapshot import` assess the selected ref before source resolution, network collection, or Git object writes. `Publish` also accepts the expected assessment state, rejects a changed precondition, and rechecks selected ref presence and tip, markers, and cached peers after `update-ref` acknowledges `prepare: ok` and before `commit`. A symbolic or dangling symbolic tracking ref for the selected branch is rejected during assessment and the final recheck. A changed state aborts the transaction with `ErrSharedRepositoryChanged` without moving the archive ref.

When the report requires acknowledgment, pass `--acknowledge-shared-repo-risk <full-ref>` naming the exact selected ref. Consent is scoped to that operation and ref, never persisted, and separate from `--acknowledge-disclosure`. A mismatched ref or missing acknowledgment fails closed. Acknowledgment does not override ownership, ancestry, origin, symbolic-ref, checkout, lock, hook, stale-parent, or validation failures. Stale foreign markers pointing to another repository are surfaced for review but do not require acknowledgment.

Hypomnema does not repair markers, change Jujutsu configuration, install hooks, or guarantee protection against external writers. Marker fixtures verify only Hypomnema's assessment and guard behavior, not Jujutsu compatibility. Behavioral Jujutsu tests and compatibility claims require explicit authorization and isolated synthetic repositories; record tool versions, configurations, and limits before making such claims.

## Remote-tracking discovery and disclosure

- When no local branch exists for the selected archive:
  - If a compatible tracking tip exists for the selected branch, `sync` continues that history. `archive` requires an unused target.
  - If remote-tracking archive tips diverge, publication stops.
  - If no matching local or tracking archive exists, `--acknowledge-disclosure` is required before creating the root commit.
- When a local branch exists, writes stop if local history is behind or diverged from any tracking tip with the same branch name. Symbolic tracking refs for that branch are rejected, including dangling refs at configured remotes. These checks use the cached tracking refs observed before the local ref transaction and are confirmed again while the transaction is prepared. A concurrent Git fetch can still update that cache.

## Incremental tree construction and atomic ref transaction

1. Validate the full `Snapshot` and render canonical files in memory before writing any Git objects.
2. Stage blobs in an owner-private (`0700`) temporary directory with generated flat filenames and write them via one batched `git hash-object -w --no-filters --stdin-paths` call.
3. Build trees bottom-up depth-by-depth using `git mktree -z --batch` with Git's canonical sort key (`name + "/"` for trees, `name` for blobs). Parent trees are read in one recursive `git ls-tree -r -t -z` pass; identical subtrees reuse the parent's existing tree OID directly.
4. Skip creating a commit when the resulting root tree OID matches the parent tree OID.
5. Create the commit with `git commit-tree` and publish via `git update-ref --no-deref --stdin`:
   - Send `start`, wait for `start: ok`.
   - Send `create` (new ref) or `update <new> <old>` (existing ref) and `prepare`, wait for `prepare: ok`.
   - Recheck symbolic ref status and worktree occupancy while prepared.
   - Confirm the context is active, send `commit`, wait for `commit: ok`, and read back the selected ref.
6. On failure, close `stdin` and wait for child exit before reading `stderr` and classifying errors (`ErrHookRejected`, `ErrConcurrentModification`, `ErrLockContention`), preserving `context.Canceled` chains.
7. On lost commit acknowledgment or cancellation around the commit check, re-read the selected ref using `context.WithoutCancel` with a short timeout. Return an explicit committed/verified-unchanged/unverified outcome and treat the write as succeeded only if the ref points to the candidate commit or a descendant; report the committed tip when cancellation races with an applied update.
8. Both filesystem hooks and named config `reference-transaction` hooks (Git 2.54+) are respected. Stale `.lock` files are never deleted automatically.

## Offline archive status

`git forge status --ref <full-ref>` reads the selected tip. For branch and tracking refs, it compares copies with the same branch name and the same provider, instance, and repository ID. A malformed peer makes the comparison unknown. A readable ref with a different identity is reported as a warning and excluded from the comparison. Run `git forge status` without a ref to see push risks for the default archive branch and its cached tracking copies. Bare status also validates manifest metadata.

`git forge status --all` lists `forge-history` and `forge-history-<name>` under `refs/heads/` and `refs/remotes/<remote>/`. Each row shows the full ref and OID, local and cached tracking state, and the identity, visibility, run window, and coverage at that tip. Unreadable or symbolic candidates appear with warnings. Git can omit dangling symbolic refs from enumeration. Inventory probes the default branch and peers of discovered histories at configured remotes. Use `--ref` to check a specific ref that is absent from the inventory. Exact ref checks reject cyclic symbolic refs. On Git 2.36–2.38, a failed recursive lookup can use the validated loose ref to identify a cycle. Use `--all --json` for the inventory object. Single-archive JSON retains its existing fields.

Both commands read local Git data. Tracking tips may be stale. The last capture window measures archive freshness at the selected tip. Live remote freshness is unknown. Use `git forge verify --ref <full-ref>` for archive integrity checks.

## Offline snapshot comparison

`git forge diff` pins the same local or cached tracking ref as `inspect`. An explicit `--ref` must name a direct ref. The selected name must be valid UTF-8 so the JSON report preserves it exactly. The reader walks the linear archive history and checks the root commit for hidden parents at a shallow boundary. It resolves both operands within that chain before reading the snapshots. It rejects unrelated commits and checks the provider, instance and repository ID against the root and tip manifests.

Each distinct endpoint tree uses one recursive `ls-tree` and one `cat-file --batch`. The reader validates the complete tree, including canonical JSON, schemas, record relationships and transcripts, before applying item filters. Use `verify` to check repository integrity and object availability beyond the endpoints.

## Offline verification

Use `git forge verify --ref <full-ref>` from an archive-only checkout of a named branch. Verification still checks the full selected archive tree.

`Verify` separates **Integrity** from **Coverage / Completeness**:

- Rejects symbolic refs, missing refs, shallow repositories (`--is-shallow-repository`), partial-clone/promisor configuration, missing reachable objects (`rev-list --objects --missing=print`), invalid ancestry chains, `git fsck --full --no-dangling` failures, non-`100644` or non-blob entries, invalid schemas, strict JSON violations, broken relational links, and tampered Markdown transcripts.
- Reports run mode, per-family coverage modes/stored counts/exclusions, unconfirmed count, and limitations separately. Passing integrity does not imply complete historical capture.

## Push-risk warnings and intentional sharing

`InspectPushRisks` reads effective Git config without modifying it (passing `--` before remote names to `git remote get-url`) and checks the branch selected for publication:

- `push.default=matching`
- `remote.<name>.mirror=true`
- wildcard or broad positive `remote.<name>.push` refspecs (negative exclusions such as `^refs/heads/forge-history` are ignored)
- explicit positive `remote.<name>.push` refspecs targeting the selected branch by name or full ref, or using the source shorthand `heads/<branch>` (`explicit_archive_push_refspec`)
- `branch.<branch>.remote` or `branch.<branch>.pushRemote` tracking config (`archive_tracking_configured`)
- multiple push URLs or push URLs rewritten via `pushurl`, `insteadOf`, or `pushInsteadOf` (credentials redacted)
- existing `refs/remotes/<remote>/<branch>` refs

`Verify` reports integrity separately from freshness, coverage, uncertainty (`unconfirmed_by_reason`), and known exclusions (`excluded_families`). `Status` reports freshness and coverage from the manifest. When multiple remote-tracking archives diverge without a local branch, both report `sync_state: "remotes_diverged"` without error or integrity failure so operators can inspect candidates and push risks offline. `ListItems` orders issues numerically, followed by pull requests numerically.

To share the archive deliberately after reviewing the destination owner, visibility, and full archive history:

```sh
git remote get-url --push --all origin
git push --no-follow-tags origin refs/heads/forge-history:refs/heads/forge-history
```

A normal full clone receives the published default and named archive branches as tracking refs. Offline `status`, `verify`, and `inspect` read those refs without contacting the remote. Restricted fetches can omit archives. For an explicit transfer and a self-contained bundle restore, see [migration and offline recovery](user-guide.md#migration-and-offline-recovery).

## Sensitive data incident runbook

Removing a file at the branch tip leaves earlier revisions intact in Git history. If sensitive data enters `forge-history`:

1. Pause synchronization, pushes, and mirror jobs. Revoke or rotate exposed secrets first.
2. Inventory affected blobs, generated Markdown transcripts, patches, and every ref, tag, backup, fork, and clone reaching them.
3. For an unpublished archive, rebuild a sanitized independent history (or rewrite only archive history in a controlled copy) while preserving source refs unchanged. If source history also contains the secret, escalate separately.
4. For a shared archive, coordinate replacement with maintainers and clone owners so old tips are not pushed back. Never run automated repository-wide expiry or `git gc --prune=now` inside an active source repository.
5. Verify the cleaned history and exclusion rules before resuming capture.
