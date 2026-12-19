# Hypomnema

Hypomnema preserves forge issue and pull request discussions, reviews, labels, and milestones inside an independent orphan `forge-history` branch in the source Git repository.

## Status

- **M0 (Archive Contract):** Complete. Versioned JSON Schema 2020-12 files, canonical records, strict JSON codec, structural and relational validation, safe complete-transcript Markdown views, and baseline/incremental fixtures.
- **M1 (Git Storage Engine):** Complete. Isolated installed-Git plumbing, branch ownership and worktree guards, depth-batched incremental tree construction, atomic conditional ref transactions, conservative recovery, push-risk inspection, offline status/verify/inspect, and the `git-forge` CLI.
- **M2 (Live GitHub Collection):** Planned. `git forge archive` and `git forge sync` return an honest placeholder message in this build.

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

## Documentation

- [Archive contract (M0)](docs/archive-contract.md)
- [Git storage engine (M1)](docs/storage-engine.md)
- [Architectural decisions](docs/decisions.md)
