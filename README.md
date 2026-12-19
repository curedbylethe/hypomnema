# Hypomnema

Hypomnema preserves forge issue and pull request discussions, reviews, labels, and milestones inside an independent orphan `forge-history` branch in the source Git repository.

## Status

- **M0 (Archive Contract):** Complete. Versioned JSON Schema 2020-12 files, canonical records, strict JSON codec, structural and relational validation, safe complete-transcript Markdown views, and baseline/incremental fixtures.
- **M1 (Git Storage Engine):** Complete. Isolated installed-Git plumbing, branch ownership and worktree guards, depth-batched incremental tree construction, atomic conditional ref transactions, optimistic parent pinning, conservative recovery, push-risk inspection, offline status/verify/inspect, and the `git-forge` CLI.
- **M2 (GitHub Collector):** Complete. Pinned GitHub.com REST `2026-03-10` collection, source binding, read-only auth, pagination truncation detection with overlapping continuation windows, rate-limit handling, and atomic baseline archival.
- **M3 (Incremental Synchronization):** Complete. Independent stream checkpoints, affected-parent PR/review refresh, newly enabled family backfill, rename/transfer/permission guards, explicit full reconciliation with safe retention probing, and `git forge archive`, `git forge sync`, and `git forge sync --full` workflows.

## Install and collision check

Requires Go 1.24+ (standard library only; zero third-party Go dependencies) and Git 2.36+.

```sh
go build -o git-forge ./cmd/git-forge
```

Other tools also install an executable named `git-forge`. Before placing `git-forge` on `PATH`, check for an existing binary or Git alias:

```sh
command -v git-forge
git config --get alias.forge
git forge --version
```

This project's binary prints:

```text
hypomnema git-forge v0.1.0-dev (format v1)
```

Do not overwrite another installation silently.

## Live GitHub usage

Create an initial full archive (reads `origin` by default, or pass `--remote <name>` / `--repo <owner/repo>`):

```sh
git forge archive --acknowledge-disclosure
```

Synchronize incrementally or run full reconciliation (revisiting all PR reviews and probing absent records):

```sh
git forge sync
git forge sync --full
```

Optional read-only authentication is read from `--token-file <path>`, `HYPOMNEMA_GITHUB_TOKEN`, `GITHUB_TOKEN`, or `GH_TOKEN`. Missing credentials use anonymous access. Tokens are never passed to Git subprocesses or forwarded on redirects.

## Offline usage

Import a validated snapshot fixture into `refs/heads/forge-history`:

```sh
git forge snapshot import --from internal/archive/testdata/v1_baseline --acknowledge-disclosure
git forge snapshot import --from internal/archive/testdata/v1_incremental
```

Inspect status, integrity, and archived records offline:

```sh
git forge status
git forge verify
git forge inspect list
git forge inspect issue 17
git forge inspect --json pr 42
git forge inspect file manifest.json
```

Read the archive directly with plain Git commands:

```sh
git show forge-history:README.md
git show forge-history:pulls/42/README.md
git grep -n -i -F 'race condition' forge-history -- '*.json'
git log -p forge-history -- manifest.json
```

## Safety and portability

- Hypomnema never pushes, fetches, runs `gc`, installs hooks, deletes `.lock` files, or edits `.git/config`.
- First archive write requires `--acknowledge-disclosure` because future broad pushes (`git push --all`, `git push --mirror`, wildcard refspecs) can share `refs/heads/forge-history` and its full history.
- To push source history without the archive, use an explicit refspec such as `git push origin refs/heads/main:refs/heads/main`.
- To share the archive intentionally after reviewing the destination and history, push `git push origin refs/heads/forge-history:refs/heads/forge-history`.

## Verification

```sh
go test -race -count=1 ./... && go vet ./...
```

Opt-in bounded live GitHub validation (read-only against GitHub, writes only to a temporary repository):

```sh
HYPOMNEMA_LIVE_GITHUB_TEST=1 go test -v -count=1 ./internal/github -run TestLiveGitHubBoundedValidation
```

## Documentation

- [Archive contract (M0)](docs/archive-contract.md)
- [Git storage engine (M1)](docs/storage-engine.md)
- [GitHub collector and incremental sync (M2/M3)](docs/github-sync.md)
- [Architectural decisions](docs/decisions.md)
