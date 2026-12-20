# Hypomnema

Hypomnema preserves GitHub.com issue and pull request discussions, submitted reviews, inline review comments, labels, and milestones inside an independent orphan `forge-history` branch in the source Git repository. Canonical JSON records stay machine-readable and searchable with ordinary Git, while generated Markdown files provide complete, safely rendered offline conversation transcripts.

## Release status

**v0.1.0 (prepared; not yet tagged):** Milestones M0–M5 are complete (archive contract, isolated Git storage engine, GitHub.com REST `2026-03-10` collector, incremental sync & full reconciliation, CLI UX & documentation, end-to-end validation, and reproducible cross-platform release packaging).

## Install and collision check

Requires **Git 2.36+** (and **Go 1.24+** only when building from source; zero third-party Go dependencies).

```sh
# Build from source
go build -o git-forge ./cmd/git-forge
```

For prebuilt archives (`darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`, `windows/amd64`), verify `SHA256SUMS` before extracting (see [docs/user-guide.md](docs/user-guide.md) and [docs/releasing.md](docs/releasing.md)).

Other tools also install an executable named `git-forge`. Check for an existing binary or Git alias before placing Hypomnema on `PATH`:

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

## Quick start

### 1. Archive and synchronize from GitHub.com

```sh
# Initial baseline (reads origin by default, or pass --remote <name> / --repo <owner/repo>)
git forge archive --acknowledge-disclosure --token-file ~/.config/hypomnema/github-token

# Incremental delta (typically ~7 API calls when quiet)
git forge sync --token-file ~/.config/hypomnema/github-token

# Full reconciliation (revisits all PR reviews and probes absent records)
git forge sync --full --token-file ~/.config/hypomnema/github-token
```

Optional read-only authentication is read from `--token-file <path>`, `HYPOMNEMA_GITHUB_TOKEN`, `GITHUB_TOKEN`, or `GH_TOKEN`. Missing credentials use anonymous access. Tokens are scrubbed from diagnostics, never sent to Git subprocesses, and never forwarded on redirects.

### 2. Inspect status, integrity, and records offline

```sh
git forge status
git forge verify
git forge inspect list
git forge inspect issue 17
git forge inspect pr 42 --json
git forge inspect file manifest.json
```

Read the archive directly with plain Git commands (no `git-forge` required):

```sh
git show forge-history:README.md
git show forge-history:pulls/42/README.md
git ls-tree -r --name-only forge-history -- pulls/42/
git grep -n -i -F 'race condition' forge-history -- '*.json'
git log -p forge-history -- pulls/42/record.json
git log -p forge-history -- manifest.json
```

In a fresh clone without a local branch, replace `forge-history` with `refs/remotes/origin/forge-history`.

### 3. Import a local snapshot fixture offline

```sh
git forge snapshot import --from internal/archive/testdata/v1_baseline --acknowledge-disclosure
git forge snapshot import --from internal/archive/testdata/v1_incremental
```

## Safety and portability

- Hypomnema never pushes, fetches, runs `gc`, installs hooks, deletes `.lock` files, or edits `.git/config`.
- First archive write requires `--acknowledge-disclosure` and prints detected repository push risks before proceeding, because future broad pushes (`git push --all`, `git push --mirror`, wildcard refspecs) or backups can expose `refs/heads/forge-history` and its full history.
- Push source code without the archive using an explicit refspec: `git push origin refs/heads/main:refs/heads/main`.
- Share the archive intentionally only after reviewing destinations, audience, and full archive history: `git push origin refs/heads/forge-history:refs/heads/forge-history`.
- Ordinary full clones discover `refs/remotes/origin/forge-history`, inspect it offline, and continue its history on the next `sync` without creating a second root.

## Known v0.1.0 limitations

- GitHub REST provides no shared snapshot token across endpoints (`non_atomic_remote_scan`).
- Incremental syncs refresh reviews only on affected PRs until `git forge sync --full` runs (`partial_review_coverage_since_last_full`).
- Metadata-only profile: optional PR patch acquisition (`patches` marked `excluded`), edit-history backfill, GraphQL review-thread resolution state, additional forge providers, restoration, dedicated search infrastructure, and resumable multi-window staging are outside v0.1.0 scope.

## Verification

```sh
go test -race -count=1 ./... && go vet ./...
```

Opt-in bounded live GitHub validation (read-only against GitHub, writes only to a temporary repository):

```sh
HYPOMNEMA_LIVE_GITHUB_TEST=1 go test -v -count=1 ./internal/github -run TestLiveGitHubBoundedValidation
```

## Documentation

- [User guide (install, auth, sync, inspection, portability, troubleshooting, incidents)](docs/user-guide.md)
- [Archive contract (M0)](docs/archive-contract.md)
- [Git storage engine (M1)](docs/storage-engine.md)
- [GitHub collector and incremental sync (M2/M3)](docs/github-sync.md)
- [Releasing and reproducible builds (M5)](docs/releasing.md)
- [Architectural decisions](docs/decisions.md)
- [Changelog](CHANGELOG.md)

## License

Licensed under the Apache License, Version 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
