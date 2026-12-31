# Hypomnema User Guide

This guide covers installing, authenticating, operating, inspecting, publishing, and troubleshooting Hypomnema (`git-forge`).

Hypomnema preserves GitHub.com issue and pull request discussions, submitted reviews, inline review comments, labels, and milestones on an independent orphan branch (default `refs/heads/forge-history`) inside the source Git repository. Canonical records are stored as deterministic JSON; generated Markdown files provide complete, safely rendered offline conversation transcripts.

---

## 1. Installation and Collision Check

### Check prerequisites and command names

Install Git 2.36 or later and make it available on `PATH`. Source builds also require Go 1.24 or later.

Other tools use the name `git-forge`. Before installing, run `command -v git-forge` on macOS or Linux, or `Get-Command git-forge -All` in PowerShell. Run `git config --get alias.forge` to check for a Git alias. If you already have another `git-forge`, keep the two binaries in separate directories and invoke Hypomnema by its full path.

### Install with Homebrew

Run on macOS or Linux:

```sh
brew install curedbylethe/tap/hypomnema
git forge --version
```

Use `brew upgrade curedbylethe/tap/hypomnema` to upgrade and `brew uninstall curedbylethe/tap/hypomnema` to remove the program. Archive branches live in their Git repositories after uninstall.

### Install a prebuilt archive

Download the archive for your platform and `SHA256SUMS` from [GitHub Releases](https://github.com/curedbylethe/hypomnema/releases). Open a terminal in the download directory and check the archive before extracting it.

| Platform | Archive suffix |
| --- | --- |
| macOS, Apple silicon | `darwin-arm64.tar.gz` |
| macOS, Intel | `darwin-amd64.tar.gz` |
| Linux, x86-64 | `linux-amd64.tar.gz` |
| Linux, ARM64 | `linux-arm64.tar.gz` |
| Windows, x86-64 | `windows-amd64.zip` |

On macOS or Linux, set `archive` to the filename you downloaded. Check the matching entry and extract only if verification succeeds.

```sh
archive=hypomnema-v0.2.0-darwin-arm64.tar.gz
awk -v file="$archive" '$2 == file { print }' SHA256SUMS |
  shasum -a 256 -c - &&
  tar -xzf "$archive"
```

On Linux, use `sha256sum -c -` if `shasum` is unavailable. On Windows, use PowerShell:

```powershell
$archive = 'hypomnema-v0.2.0-windows-amd64.zip'
$entry = Get-Content SHA256SUMS | Where-Object { ($_ -split '\s+', 2)[1] -eq $archive }
if (!$entry -or (Get-FileHash $archive -Algorithm SHA256).Hash -ne ($entry -split '\s+')[0]) {
    throw 'Archive checksum verification failed'
}
Expand-Archive $archive
```

Move the extracted `git-forge` or `git-forge.exe` to a directory on `PATH`. Run `git forge --version` and check that it reports the version you downloaded.

### Build from source

From a checkout of [Hypomnema](https://github.com/curedbylethe/hypomnema), run:

```sh
go build -o git-forge ./cmd/git-forge
```

On Windows use `-o git-forge.exe`. Move the binary to a directory on `PATH`, or invoke it by its full path. A source build without release metadata reports a version ending in `-dev`.

---

## 2. Authentication

Authentication is optional for small public repositories (GitHub allows roughly 60 unauthenticated requests per hour per IP). For private or larger public repositories, use a **read-only** GitHub token.

### Recommended permissions (fine-grained personal access token)

Grant read-only access to the target repository:

- **Metadata:** Read-only (granted automatically)
- **Issues:** Read-only
- **Pull requests:** Read-only

No write permissions are required or used.

### Providing a token

Hypomnema checks token sources in this order:

1. `--token-file <path>` (recommended; keeps tokens out of shell history and process lists)
2. `HYPOMNEMA_GITHUB_TOKEN`
3. `GITHUB_TOKEN`
4. `GH_TOKEN`

If you use a token file, pass `--token-file <path>` on every `archive` and `sync` run, including `sync --full`.

Example with a private token file:

```sh
chmod 600 ~/.config/hypomnema/github-token
git forge archive --acknowledge-disclosure --token-file ~/.config/hypomnema/github-token
```

### Security behavior

- Tokens are scrubbed from progress messages and error output.
- Tokens are never passed to Git subprocesses.
- Redirects are never auto-followed (`Authorization` headers cannot leak to another host).
- Production CLI requests always target `https://api.github.com` with no flag or environment override.
- **SAML SSO:** If an organization requires SSO authorization, GitHub returns an `X-GitHub-SSO` header. Hypomnema fails closed rather than saving partial results; authorize the token for SSO and retry.
- **Access downgrade:** Syncing anonymously against an archive originally collected with a token fails closed (`ErrAccessDowngraded`) to prevent mistaking hidden private records for disappearance.

---

## 3. Archiving and Source Binding

Run inside your source Git repository (or pass `--repo-dir <path>`):

```sh
git forge archive --acknowledge-disclosure
```

### Source resolution

- Default: reads the `origin` remote fetch URL (supports `https://github.com/...`, `ssh://git@github.com/...`, and `git@github.com:...`).
- `--remote <name>`: resolves a different GitHub.com remote.
- `--repo <owner/repo>`: selects a GitHub.com repository explicitly (mutually exclusive with `--remote`). If `origin` exists and differs (or is ambiguous), `--allow-source-mismatch` is required.

Hypomnema pins every request to `X-GitHub-Api-Version: 2026-03-10` and performs preflight and postflight repository identity checks (`repository_id`, `owner_id`, `visibility`, feature flags).

### Replicas and independent discussions

Use a tracking copy to continue the same GitHub repository's history. Use a fresh archive for a replacement repository or mirror with its own repository ID.

For example, with a remote named `mirror`:

```sh
git forge archive --archive-name mirror --remote mirror --acknowledge-disclosure
git forge sync --archive-name mirror --remote mirror
git forge inspect --ref refs/heads/forge-history-mirror list
```

Use 1–63 lowercase ASCII letters or digits for the name. Single hyphens can separate groups. Without `--archive-name`, the write commands (`archive`, `sync`, and `snapshot import`) target `forge-history`. Pass the same name to `sync --full` as to incremental `sync`.

A new baseline uses its own records, aliases, coverage, checkpoints, access, and uncertainty. Existing archive branches still require the same GitHub repository ID. The owner and source override flags cannot authorize an ID change. Use `git forge status --all` to find local and cached tracking refs for each history.

### First-write disclosure

Before creating a new orphan root, Hypomnema prints the disclosure and any push risks for the selected branch. Creating that root requires `--acknowledge-disclosure`. A sync from a cached tracking tip continues the existing archive history.

### Shared Jujutsu repository risk

If Git and Jujutsu share a repository, Jujutsu bookmark `import`/`export`, `forget`, `abandon`, or history rewrites can move or remove an archive ref. `git forge status` reports `.jj` markers found at main and linked worktree roots, selected ref and tip or absence, cached tracking archive peers, blockers, exposure, and limitations without invoking `jj`.

`archive`, `sync`, and `snapshot import` check the selected ref before source resolution, network collection, or object writes, and recheck shared state before committing the ref transaction. Shared or ambiguous markers, dangling or unreadable marker data, or an inaccessible linked worktree require `--acknowledge-shared-repo-risk <full-ref>` naming the exact selected ref, for example `--acknowledge-shared-repo-risk refs/heads/forge-history`. Consent applies only to that operation and ref, is never persisted, and is separate from `--acknowledge-disclosure`. It never overrides ownership, ancestry, origin, symbolic-ref, checkout, lock, hook, stale-parent, or validation errors.

An existing marker pointing to a different repository is reported as stale/foreign and does not block by itself. Absent markers do not prove isolation: separate Jujutsu workspaces can share the Git repository without an adjacent marker. Hypomnema does not invoke `jj`, repair markers, or change configuration, and makes no Jujutsu compatibility guarantee. Do not run behavioral Jujutsu tests or claim compatibility without explicit authorization and isolated synthetic repositories, recording tool versions, configurations, and limits.

### Progress and cancellation

- Progress lines print on `stderr` for each family (`repo`, `labels`, `milestones`, `issues`, `pulls`, `issue_comments`, `review_comments`, `catch_up`, `reviews`, `reconcile`, `gitstore`).
- Pass `--quiet` to suppress progress, or `--json` for machine-readable output on `stdout`.
- Interrupting with `Ctrl-C` (`SIGINT`) or `SIGTERM` cancels with exit code `130`. Publication uses one conditional `update-ref` transaction: cancellation before the commit leaves archive tips and checkpoints untouched, while cancellation during the transaction re-checks the archive ref with a short timeout and reports whether it was updated, verified unchanged, or unverified.

---

## 4. Incremental Synchronization and Full Reconciliation

### Incremental sync

```sh
git forge sync
```

- Uses independent per-family checkpoints recorded at the previous run's server-derived `run.start` minus `--overlap-seconds` (default `300`, explicit `0` allowed).
- Quiet deltas typically require ~7 API calls when nothing changed.
- Refreshes affected PRs (from `/issues`, `/issues/comments`, and `/pulls/comments` deltas) and scans their reviews. Untouched PR reviews remain honestly marked `mode: affected_parents` with limitation `partial_review_coverage_since_last_full`.
- Records absent from a delta are left untouched; absence in a delta carries no meaning.

### Full reconciliation

```sh
git forge sync --full
```

Run periodically to:

- Revisit reviews on **all** observed PRs (captures review edits or dismissals that do not bump PR timestamps).
- Cross-check PR membership against `/issues` markers and repair mutable-pagination omissions.
- Probe previously archived records absent from the full scan:
  - Issue `410 Gone` (with `has_issues=true` and deletion message): marked `unconfirmed` with `provider_deleted_410`; prior bytes retained.
  - Issue/PR `301 Moved Permanently`: marked `unconfirmed` with `transferred` and redacted destination provenance; destination repository is never imported.
  - `404 Not Found` (or generic `410`): marked `probe_unavailable`; prior bytes retained.
  - Absent labels (no by-ID lookup endpoint): marked `absent_in_full_scan`; prior bytes retained.
- Clear `unconfirmed` entries when previously absent records reappear.

### Renames, ownership changes, and feature flags

- **Repository rename (same `repository_id`):** prior slug is preserved in `origin.aliases` automatically.
- **Slug reuse (different `repository_id`):** hard stop (`ErrOriginMismatch`).
- **Owner or visibility change:** pauses until `--allow-owner-change` is explicitly supplied.
- **Feature enabled (`false -> true`):** triggers automatic backfill for the newly enabled families.
- **Feature disabled (`true -> false`):** promotes to full reconciliation and fails closed if records vanish without confirmed deletion or transfer.
- **Mid-run feature flag change:** aborts cleanly (`ErrFeatureFlagsChanged`) so the next run observes the transition.

### Rate limits and pagination caps

- Primary (`X-RateLimit-Remaining: 0`) and secondary (`429`, `Retry-After`) limits trigger bounded waits with progress reporting and cancellation support.
- Permission `403` errors are never retried.
- Capped or truncated `updated`-ascending comment feeds (e.g., terminal full pages or HTTP `422` ceilings) are probed descending and recovered using overlapping intra-run `since` windows. Saturated equal-timestamp buckets fail closed without advancing `+1s`.

---

## 5. Offline Inspection and Independent Discovery

Everything in `refs/heads/forge-history` is ordinary Git content. No running service or GitHub connectivity is required.

### Using `git forge inspect`

Flags (`--repo-dir`, `--ref`, `--json`) may appear before or after the subcommand:

```sh
git forge inspect list
git forge inspect issue 17
git forge inspect pr 42
git forge inspect pr 42 --json
git forge inspect file manifest.json
git forge inspect --ref refs/remotes/origin/forge-history list
```

`inspect list` sorts issues numerically, followed by pull requests numerically.

### Compare captures

Run `git forge diff` to see what changed from the first parent to the selected archive tip. At the first capture, the comparison starts from an empty archive. An added issue may already have existed on GitHub for years.

```sh
git forge diff
git forge diff --issue 17
git forge diff --pr 42 --json
```

To choose two commits, pass them in the order you want to compare them. For example, on a local `forge-history` branch with at least two captures, this compares the previous capture with the latest one.

```sh
git forge diff forge-history^ forge-history
```

Both commits must belong to the selected archive. Use full commit IDs, unique prefixes of at least four hexadecimal digits, or the selected ref. You can shorten `refs/heads/forge-history` to `forge-history` and `refs/remotes/origin/forge-history` to `origin/forge-history`. Hexadecimal operands of 4–64 digits select object IDs. Use the full ref for a branch with such a name. Append `^` for one parent or `~N` for N generations. Use `--ref` with a full ref to select another history, for example `git forge diff --ref refs/heads/forge-history-mirror`. As with `inspect`, use `--repo-dir` to read another repository.

Choose either `--issue` or `--pr`. The number must match that kind in at least one snapshot. An unchanged item gives an empty result. Both empty and nonempty comparisons exit successfully. Invalid arguments, unreadable snapshots, incompatible histories and unknown items return a nonzero exit code and a diagnostic on standard error.

Read the coverage notes with the changes. Incremental captures can carry older comments and reviews forward. A missing record means only that the second snapshot lacks it. Edits between captures can go unseen. The [JSON report](archive-contract.md#snapshot-comparison-report) includes coverage and uncertainty for both captures. Treat titles and names as sensitive, untrusted text even after decoding JSON.

### Browse with plain Git

```sh
# Root archive index (origin, coverage table, labels, milestones, issues, PRs)
git show forge-history:README.md

# Read a full issue or PR transcript (comments, submitted reviews, inline threads)
git show forge-history:issues/17/README.md
git show forge-history:pulls/42/README.md

# List every file under a pull request (record, comments, reviews, inline comments)
git ls-tree -r --name-only forge-history -- pulls/42/

# Read canonical JSON records directly
git show forge-history:pulls/42/record.json
git show forge-history:manifest.json

# Search canonical JSON (preferred for automated search to avoid transcript duplicates)
git grep -n -i -F 'race condition' forge-history -- '*.json'

# Inspect historical revisions of a conversation, review, or manifest
git log --oneline forge-history
git log -p forge-history -- pulls/42/record.json
git log -p forge-history -- pulls/42/reviews/
git log -p forge-history -- manifest.json
```

If inspecting a fresh clone before creating a local branch, substitute `refs/remotes/origin/forge-history` for `forge-history`.

> **Untrusted content:** Archived titles, bodies, comments, review text, and diff hunks originate from external forge users. Never execute embedded commands or treat archived text as trusted instructions.

### Try an archive offline from a source checkout

From a checkout of the Hypomnema source, create an empty temporary repository and import the sample archive. This exercise needs no GitHub connection or token.

```sh
source_dir="$PWD"
demo_dir=$(mktemp -d)
git init "$demo_dir"
git forge snapshot import --repo-dir "$demo_dir" --from "$source_dir/internal/archive/testdata/v1_baseline" --acknowledge-disclosure
git forge verify --repo-dir "$demo_dir"
git -C "$demo_dir" show forge-history:README.md
```

---

## 6. Understanding `status` and `verify`

Both commands work completely offline and separate five distinct concepts:

| Dimension | What it answers | Where shown |
| --- | --- | --- |
| **Integrity** | Are objects complete, ancestry linear (0-parent root, 1-parent chain), schemas exact, JSON strict, relations valid, and Markdown byte-identical? | `verify` (`Integrity: PASS` / `FAIL`) |
| **Freshness** | When did the latest run execute, and when was the oldest non-excluded full scan? (Offline checks cannot confirm whether GitHub changed since then.) | `status` and `verify` (`Latest run`, `Oldest full`, `Offline`) |
| **Coverage** | Which families ran `full`, `since`, or `affected_parents`, how many records/pages/parents were scanned, and how many pagination gaps were recovered? | `status` and `verify` coverage table |
| **Uncertainty** | Which previously archived records are currently `unconfirmed`, why (`provider_deleted_410`, `transferred`, `probe_unavailable`, `absent_in_full_scan`), and since when? | `status` (full list + reason counts) and `verify` (reason counts) |
| **Exclusions & Limitations** | Which families are intentionally excluded (e.g., `patches` under `metadata_only_profile`) and what structural limits apply (`non_atomic_remote_scan`, `no_edit_backfill`, `no_thread_resolution`, `partial_review_coverage_since_last_full`, `provider_comment_count_discrepancy`)? | `status` and `verify` |

Passing `Integrity: PASS` does **not** mean the archive is up to date or complete with respect to every historical GitHub event.

When multiple remote-tracking archives diverge without a local branch, both `status` and `verify` report `remotes_diverged` without treating selection divergence as an integrity failure; `verify` exits 0 with integrity not checked.

Pass `--json` to either command for structured automation output. `status` and `status --all --json` also include the offline shared Jujutsu repository report (`shared_repository`).

---

## 7. Disclosure, Intentional Publication, and Clone Portability

### What Hypomnema guarantees — and does not guarantee

- **Guaranteed:** Hypomnema never runs `git push`, `git fetch`, `git gc`, or `git prune`, never edits `.git/config`, never installs hooks, and never touches source refs, `HEAD`, `.git/index`, or working tree files.
- **Not guaranteed:** Other Git commands (`git push --all`, `git push --mirror`, wildcard push refspecs, `git bundle --all`), mirror jobs, or backups can carry `refs/heads/forge-history` and its **entire history** (including edited-away text and historical secrets).

### Push-risk diagnostics

`git forge status` and initial disclosure warnings inspect effective Git configuration read-only and report:

- `push_default_matching` (`push.default=matching`)
- `mirror_remote` (`remote.<name>.mirror=true`)
- `wildcard_push_refspec` (positive broad/wildcard push refspecs; negative exclusions like `^refs/heads/forge-history` are not flagged)
- `explicit_archive_push_refspec` (non-negative push refspecs explicitly targeting `forge-history`, including `heads/forge-history` source shorthand)
- `multiple_push_urls` and `rewritten_push_url` (`pushurl`, `insteadOf`, `pushInsteadOf`, credentials redacted)
- `archive_tracking_configured` (`branch.forge-history.remote` or `pushRemote`)
- `existing_remote_archive` (`refs/remotes/<name>/forge-history` present)

### Pushing source code without the archive

```sh
git push origin refs/heads/main:refs/heads/main
```

### Sharing the archive intentionally

Before publishing `forge-history`, review:

1. All resolved push destinations: `git remote get-url --push --all origin`
2. Destination repository owner, visibility, and access audience.
3. The entire reachable archive history (not only the tip commit).

When authorized, push with an explicit refspec (never `--force` or `--mirror` as routine practice):

```sh
git push --no-follow-tags origin refs/heads/forge-history:refs/heads/forge-history
```

### Clone portability and continuation

- A normal full clone receives `refs/remotes/origin/forge-history` when published.
- Offline `status`, `verify`, and `inspect` discover `refs/remotes/origin/forge-history` automatically (`sync_state: remote_only`).
- Running `git forge sync` inside the clone continues `refs/remotes/origin/forge-history` into local `refs/heads/forge-history` **without creating a second orphan root**.
- If local and remote-tracking tips diverge (`diverged` or `remotes_diverged`), or if local is behind (`local_behind`), Hypomnema stops before spending API quota. Reconcile manually before retrying.
- Shallow clones fail `git forge verify` (`Shallow: true`) because full archive history portability cannot be confirmed. Single-branch clones may omit `forge-history`; fetch it explicitly with `git fetch origin refs/heads/forge-history:refs/remotes/origin/forge-history` before running `archive` so you do not create a second root.
- Designate a single writer clone per archive.


### Migration and offline recovery

#### Before a transfer or fork detachment

1. Open representative PRs on the forge and identify their base repositories. GitHub lists a PR under the repository that owns its base, even when the head comes from a fork. A source-code remote or mirror can contain the same commits and have a different set of discussions. Capture each repository that owns discussions you need.
2. While authorized access remains, stop other archive writers and run `git forge sync --full` for each GitHub.com source you intend to move. Keep its original archive selection and use the matching `--remote` or `--repo`. If a source has no history yet, run `archive` with the appropriate name and review the disclosure before acknowledging it.
3. Run `git forge verify --ref <full-ref>` for each intended tip. Check integrity, per-family coverage, exclusions, unconfirmed records, limitations, and representative transcripts. Compare expected PRs and discussions with what you can still see on the forge. A full run captures observations available to your account during the run.
4. Save `git forge status --all --json` in a private place outside the repository. Record the intended entries by full ref, provider, instance, repository ID, and tip OID. Also record the slug, owner, visibility, approved audience, and capture time. If local and tracking tips differ, identify which verified tip you intend to transfer before proceeding. Keep this inventory with the backup and record a new inventory if any intended tip advances.

#### Choose the archive by repository identity

- **Same-ID transfer or rename.** Confirm the provider, instance, and repository ID still match and spot-check that PRs and discussions survived. Keep the existing archive branch and reconcile fully against the new source location. Review any owner or visibility change before supplying `--allow-owner-change`. If native IDs or records unexpectedly changed, pause collection and keep the pre-move backup.
- **Replacement repository.** Preserve the old ref and baseline the replacement into a named branch, such as `forge-history-replacement`. Keep using that name when syncing the replacement. A reused slug with a different repository ID is a different source.
- **Simultaneous mirrors.** Give each distinct repository that owns discussions its own archive branch and reconcile each independently. Multiple Git remotes carrying copies of the same archive use the same archive history.
- **Cross-provider move.** Hypomnema collects from GitHub.com. After a move to another provider, the transferred v1 archive remains readable offline. Collection can continue only for GitHub.com sources that remain accessible. Git transfer does not import the archived discussions into the new forge's issue tracker.

#### Transfer and restore all intended refs

Review the complete reachable history of every branch, including edited-away content in old commits. Confirm the destination owner, visibility, access audience, and resolved push URLs. Treat bundles and inventories as private backups unless their audience is approved. Publication is a manual Git operation.

The examples use the default and replacement archive branches. Substitute the exact refs from your inventory. If you hold only tracking refs, use the verified tracking ref as the source of the push or fetch and explicitly map it to the intended destination branch.

**Full clone from an approved Git destination.** After transferring the source branches, push the reviewed archive branches separately, then make a fresh full clone. Use `--no-follow-tags` to exclude annotated tags that Git can otherwise follow from those branches.

```sh
git remote get-url --push --all destination
git push --no-follow-tags destination \
  refs/heads/forge-history:refs/heads/forge-history \
  refs/heads/forge-history-replacement:refs/heads/forge-history-replacement
git clone <destination-url> recovery-clone
```

The archive refs normally appear under `refs/remotes/origin/` in the clone. Single-branch clones and restricted fetch refspecs can omit them. From a non-shallow clone, fetch each missing archive explicitly while the destination is reachable. For example:

```sh
git fetch origin \
  refs/heads/forge-history:refs/remotes/origin/forge-history \
  refs/heads/forge-history-replacement:refs/remotes/origin/forge-history-replacement
```

**Self-contained archive bundle.** From a full repository with the verified local archive branches, list each intended archive ref by name. Use an absolute path in private storage. Use no revision ranges or exclusions so recovery requires no earlier objects.

```sh
bundle=/absolute/private/path/archives.bundle
git bundle create "$bundle" refs/heads/forge-history refs/heads/forge-history-replacement
git init -b main recovery-bundle
git -C recovery-bundle bundle verify "$bundle"
git -C recovery-bundle fetch "$bundle" \
  refs/heads/forge-history:refs/heads/forge-history \
  refs/heads/forge-history-replacement:refs/heads/forge-history-replacement
```

This bundle contains the two archive histories. Preserve source branches separately if you need to recover the code. If an archive exists only at a tracking ref, make a local branch at the verified tip in a disposable copy before bundling, or name the tracking ref in the bundle and map it to the intended branch on restore.

#### Per-ref backup and lost or moved name recovery

Save each selected ref independently: full ref name, provider, instance, repository ID, tip OID, and a verified transcript. Create one self-contained bundle per ref so loss or movement of one name cannot hide the other history:

```sh
private_bundles=/absolute/private/path
git bundle create "$private_bundles/forge-history.bundle" refs/heads/forge-history
git bundle create "$private_bundles/forge-history-replacement.bundle" refs/heads/forge-history-replacement
git bundle verify "$private_bundles/forge-history.bundle"
git bundle verify "$private_bundles/forge-history-replacement.bundle"
```

Record which saved ref and OID each bundle represents. If a name is lost or moved by another tool, restore from the saved bundle into a fresh repository with the exact destination ref; do not reuse a moved name or force-update an existing branch. Before you fetch into an intended destination name, confirm that the name is absent (`git rev-parse --verify <ref>` fails) and is not a direct symbolic ref (`git symbolic-ref -q <ref>` fails). A dangling symbolic ref also fails `git rev-parse --verify`, and fetching onto it can leave the symbolic ref in place while writing its target branch; use a fresh repository when either check is uncertain. If a name already exists with a different tip, do not fetch the bundle onto that name: even an ancestor tip accepts a plain fetch as a fast-forward and silently moves the name. Preserve the existing ref (keep it, or save its own bundle), restore the saved bundle into a fresh repository or an unused recovery ref such as `refs/heads/forge-history-recovery`, compare both tips against your inventory, and stop for review before any promotion. For example, for the default ref:

```sh
git init -b main restore-default
git -C restore-default bundle verify "$private_bundles/forge-history.bundle"
git -C restore-default fetch "$private_bundles/forge-history.bundle" \
  refs/heads/forge-history:refs/heads/forge-history
git -C restore-default rev-parse refs/heads/forge-history
```

Restore the named ref the same way in a fresh repository (or the same fresh repository using its distinct ref name, after both absence checks pass), then compare each restored tip OID, repository ID, `git forge verify --ref <full-ref>`, and representative transcript against the saved inventory. To recover a repository that still has a different tip under the intended name, do not fetch onto that name: a plain fetch refuses a non-fast-forward update, but it silently fast-forwards an ancestor tip to the bundle tip. Preserve that conflicting copy (keep the ref or save its own bundle), restore into an unused recovery ref, and stop for review; never force or overwrite it. Stop on any inventory mismatch rather than declaring one branch's success proof for another.

Review the disclosure risk before creating backups or restoring into a publishable repository: every reachable commit is included, including edited-away or deleted content, earlier revisions, and embedded secrets. Treat bundles and saved inventories as private backups unless their audience is approved, and review destination owner, visibility, access audience, and all resolved push URLs before publishing.

#### Verify without the old host

Run `git forge status --all --json` in the recovery repository. Match each saved entry to its destination ref, allowing for the planned mapping from `refs/heads/` to `refs/remotes/origin/` in a clone. Compare provider, instance, repository ID, and exact tip OID. Investigate any extra, missing, or mismatched entry before retiring the old repository. A successful `verify` for the default branch can coexist with a missing named branch.

Run `git forge verify --ref <full-ref>` for each restored ref. Check a representative PR on each ref, including the same number on both when numbers overlap. For the bundle example:

```sh
git -C recovery-bundle forge inspect --ref refs/heads/forge-history pr 42
git -C recovery-bundle forge inspect --ref refs/heads/forge-history-replacement pr 42
git -C recovery-bundle show refs/heads/forge-history:pulls/42/README.md
git -C recovery-bundle show refs/heads/forge-history-replacement:pulls/42/README.md
```

v0.1.0 can read a named v1 history with an explicit `--ref` for `verify` and `inspect`. Use plain Git to enumerate refs and inspect their manifests with that version. It lacks `status --all` and `--archive-name`, and its status and push diagnostics cover less of the named archive topology. Upgrade writers before resuming named archive syncs.

---

## 8. Troubleshooting

| Symptom | Cause and resolution |
| --- | --- |
| `archive error: initial archive write requires disclosure acknowledgment` | Review the printed push-risk warnings, then pass `--acknowledge-disclosure`. |
| `shared Jujutsu repository risk requires acknowledgment for the selected ref` | Review the shared-repository report from `git forge status`, including markers, uncertainty, exposure, and limitations. If sharing is intended, pass `--acknowledge-shared-repo-risk <full-ref>` for this operation and exact ref only. For ambiguous/inaccessible markers, inspect or repair the linked worktree/.jj marker outside Hypomnema before retrying. |
| `shared repository markers changed during publication` | Another process changed markers or cached tracking peers mid-run. Inspect `git forge status`, confirm the repository state, and retry the operation if safe. |
| `github authentication failed (401)` | Token expired, revoked, or malformed. Check `--token-file` or token env vars. |
| `github access denied (403)` | Missing read-only `Issues` or `Pull requests` permission. Never retried as throttling. |
| `github SAML SSO authorization required` | Token lacks organization SSO authorization. Authorize the token in GitHub settings and retry. |
| `github rate-limit budget exhausted` | Anonymous limit (60 req/hr) or token quota hit. Supply a token or wait for reset. |
| `github access class downgraded` | Archive was created authenticated; supply a token instead of syncing anonymously. |
| `github source repository does not match local origin` | `--repo` differs from `origin` (or `origin` is ambiguous). Verify remote or pass `--allow-source-mismatch`. |
| `origin owner or visibility changed` | Review the new owner/visibility and re-run with `--allow-owner-change` if authorized. |
| `local archive branch is behind remote-tracking archive` | Fast-forward `refs/heads/forge-history` manually from the reviewed remote, then re-run `sync`. |
| `local and remote archive histories diverged` | Inspect `git forge status` and resolve divergence manually before writing. |
| `archive ref modified concurrently` | Another writer updated `forge-history` mid-run. Re-run `sync` against the latest tip. |
| `archive ref lock contention` | Another Git process holds `forge-history.lock` (or a stale lock remains after a crash). Hypomnema never deletes `.lock` files; confirm no Git process is active before removing a stale lock manually. |
| `archive branch is checked out or targeted by HEAD` | Switch `HEAD` or remove the linked worktree checking out `forge-history`. |
| `reference-transaction hook rejected archive update` | Repository policy hook declined the ref update. Review hooks listed in `git forge status`. |
| `hostile inherited Git environment variable` | Unset `GIT_DIR`, `GIT_WORK_TREE`, `GIT_CONFIG*`, `GIT_OBJECT_DIRECTORY`, or similar overrides before running `git forge`. |
| `repository is shallow` on `verify` | Full archive history is absent. Unshallow or perform a full clone before verifying portability. |
| `github updated_at bucket saturated` | Too many items share one timestamp bucket past a pagination cap. Retry later; Hypomnema refuses to skip records via `+1s`. |

---

## 9. Sensitive-Data Incident Handling

Removing a file or comment from the latest archive commit leaves earlier revisions intact in Git history. If a secret, credential, or sensitive record enters `refs/heads/forge-history`:

1. **Stop capture and publication.** Pause `sync` jobs, pushes, and automated mirrors.
2. **Revoke or rotate exposed secrets immediately.** Treat any committed credential as compromised regardless of subsequent removal.
3. **Prevent reacquisition.** Remove or redact the source item on GitHub (or exclude the affected scope) before resuming collection.
4. **Inventory reachable copies.** Check affected blobs, generated Markdown transcripts (which also contain body text), tags, remote-tracking refs, forks, backups, and other clones.
5. **Unpublished archive remediation:**
   - Inside a controlled maintenance copy, remove `refs/heads/forge-history` (or rebuild a sanitized orphan history containing only approved records).
   - Confirm source refs (`refs/heads/main`, `HEAD`, tags, source files) remain byte-identical.
   - Verify the replacement with `git forge verify` and confirm `git log -S '<marker>' forge-history` returns empty.
   - If the same secret also lives in source code history, handle source-history remediation as a separate decision.
6. **Already-shared archive remediation:**
   - Coordinate replacement with repository maintainers and clone owners so old tips are not pushed back accidentally.
   - Contact the hosting provider if cached PR/view references retain deleted blobs.
   - Never run automated repository-wide expiry or `git gc --prune=now` inside an active source repository.
7. **Re-verify before resuming.** Confirm exclusion rules and run `git forge verify` before the next `sync`. Remember that distributed Git archives cannot guarantee recall of external clones.
