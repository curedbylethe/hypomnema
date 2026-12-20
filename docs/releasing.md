# Releasing Hypomnema

This document covers reproducible release builds, cross-platform distribution, CI validation, and Homebrew publication.

## Supported release targets

`scripts/build-release.go` builds static (`CGO_ENABLED=0`) binaries with Go standard library packages only for five targets:

| Platform | Architecture | Archive format | Binary name |
| --- | --- | --- | --- |
| `darwin` | `arm64` | `.tar.gz` | `git-forge` |
| `darwin` | `amd64` | `.tar.gz` | `git-forge` |
| `linux` | `amd64` | `.tar.gz` | `git-forge` |
| `linux` | `arm64` | `.tar.gz` | `git-forge` |
| `windows` | `amd64` | `.zip` | `git-forge.exe` |

Each archive includes the binary, license and notice, README, changelog, and the Markdown guides in `docs/`.

## Reproducible local build

Run from a clean checkout at the target commit:

```sh
commit=$(git rev-parse HEAD)
go run scripts/build-release.go --version v0.2.0 --commit "$commit" --out /tmp/hypomnema-dist-a
go run scripts/build-release.go --version v0.2.0 --commit "$commit" --out /tmp/hypomnema-dist-b
diff -u /tmp/hypomnema-dist-a/SHA256SUMS /tmp/hypomnema-dist-b/SHA256SUMS
```

Determinism guarantees:

- `CGO_ENABLED=0`, `-trimpath`, `-buildvcs=false`.
- Version metadata injected via `-ldflags="-s -w -X main.version=<ver> -X main.commit=<sha>"` (optional `--date`). The script rejects `--version` values outside `v<digit>` followed by `[0-9A-Za-z._+-]`, matching the release workflow.
- Sorted archive entries, fixed epoch timestamps (`1970-01-01T00:00:00Z` in `.tar.gz`; deterministic DOS floor `1980-01-01T00:00:00Z` in `.zip`), normalized file modes (`0755` binary, `0644` docs), zero UID/GID, empty gzip header name/mtime, portable gzip OS byte (`255`).
- Sorted `SHA256SUMS` generated from final archive bytes.

Verify version reporting on the extracted local binary:

```sh
./git-forge --version
# hypomnema git-forge v0.2.0 (format v1, commit <12-char-sha>)
```

## CI and release workflows

- `.github/workflows/ci.yml` runs on `push` to `main` and on pull requests across `ubuntu-latest` and `macos-latest`:
  - Checks `go list -m all` contains only `github.com/curedbylethe/hypomnema`.
  - Runs `go test -race -count=1 ./... && go vet ./...`.
  - Runs the reproducible release builder twice on Linux and diffs `SHA256SUMS`.
- `.github/workflows/release.yml` runs on `workflow_dispatch` or tag push matching `v*`:
  - Re-runs the dependency check, race test suite, and `go vet`.
  - Builds all five archives twice and verifies identical `SHA256SUMS`.
  - Uploads release artifacts and creates a GitHub Release only on tag pushes.

## Release checklist

Run these checks on the final release commit on `main`:

- [ ] Offline gate passes: `go test -race -count=1 ./... && go vet ./...`.
- [ ] Zero third-party Go dependencies confirmed (`go list -m all`).
- [ ] Reproducible build verified across two clean output directories with identical `SHA256SUMS`.
- [ ] Live acceptance measurements verified for baseline, incremental sync, full reconciliation, archive sizing, offline discovery, and clone portability.
- [ ] Review the final release changes, including the changelog and installation examples.
- [ ] Check that the release archives contain `LICENSE`, `NOTICE`, and the Markdown files linked from the README.
- [ ] Tag the verified commit only after explicit maintainer approval.
- [ ] After publication, download the release assets, check them against `SHA256SUMS`, and use the changelog entry as the release notes.

For a bounded live check, run the following command against the default public repository or set `HYPOMNEMA_LIVE_REPO` to another small public repository. The test makes read-only GitHub requests and writes to a temporary Git repository.

```sh
HYPOMNEMA_LIVE_GITHUB_TEST=1 go test -v -count=1 ./internal/github -run TestLiveGitHubBoundedValidation
```

## Publish the Homebrew formula

The [Homebrew tap](https://github.com/curedbylethe/homebrew-tap) builds Hypomnema from the tagged source and installs `git-forge`.

1. Wait for the tag and release to appear on [GitHub Releases](https://github.com/curedbylethe/hypomnema/releases). Check that all five binaries and `SHA256SUMS` appear in the release assets.
2. Download the exact source tarball from the URL in `Formula/hypomnema.rb` and set the formula's `sha256` to that file's SHA-256 digest. The binary archives have different digests.
3. Remove the old bottle block from the formula update. Open a pull request in the tap and wait for its test-bot jobs to pass.
4. Use the tap's `brew pr-pull` workflow to merge the formula and publish the new bottles. Check that the tap's `main` has the new source version and that the bottle assets match the formula's checksums.
5. From a separate installation, run `brew install curedbylethe/tap/hypomnema` and check that `git forge --version` reports the release version.
