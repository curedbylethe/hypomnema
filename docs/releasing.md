# Releasing Hypomnema

This document covers reproducible release builds, cross-platform distribution, CI validation, and Homebrew publication.

## Prepare a release

Set the Actions secret `RELEASE_TOKEN` to a fine-grained token scoped to `curedbylethe/hypomnema` with write access to contents and pull requests. The tag job requires this token to trigger publishing. For automatic Homebrew updates, set a separate `TAP_TOKEN` with the same permissions on `curedbylethe/homebrew-tap` only.

Select **Actions > Release Prep > Run workflow** on `main`. Keep the default `patch`, choose `minor` or `major`, or specify an exact version such as `0.3.0`. Use **dry_run** to preview without pushing or opening a pull request. From a clone, the equivalent GitHub CLI commands are

```sh
# Preview a patch
gh workflow run release-prep.yml -f bump_or_version=patch -f dry_run=true

# Open the release pull request
gh workflow run release-prep.yml -f bump_or_version=patch
```

Review the generated changelog and [release checklist](#release-checklist) before merging the `release/vX.Y.Z` pull request. The merge triggers validation and tagging of the merge commit. The builder reads the version from the tag.

If tagging fails, correct the credentials or validation failure and rerun the failed job for the original merge. For publication or tap failures, rerun only failed jobs in the tag run. Never move a published tag. See [release recovery](https://github.com/curedbylethe/release-infra/blob/4cfa75c00fac9b700fabbb2a6354094e939a18bf/docs/security-and-operations.md#partial-failure-recovery-runbooks) for partial uploads.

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
- Version metadata injected via `-ldflags="-s -w -X main.version=<ver> -X main.commit=<sha>"` (optional `--date`). The script rejects `--version` values outside `v<digit>` followed by `[0-9A-Za-z._+-]`.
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
- `.github/workflows/release.yml` runs on tag pushes matching `v*`:
  - Re-runs the dependency check, race test suite, and `go vet`.
  - Builds all five archives twice and verifies identical `SHA256SUMS`.
  - Removes the local manifest after comparison. GoReleaser generates the published `SHA256SUMS` from the five archives and publishes the matching changelog section as release notes.
  - Attests the published archives and requests a tap update when configured.

## Release checklist

Check the release pull request before merging and verify the assets after publication.

- [ ] Offline gate passes: `go test -race -count=1 ./... && go vet ./...`.
- [ ] Zero third-party Go dependencies confirmed (`go list -m all`).
- [ ] Reproducible build verified across two clean output directories with identical `SHA256SUMS`.
- [ ] Live acceptance measurements verified for baseline, incremental sync, full reconciliation, archive sizing, offline discovery, and clone portability.
- [ ] Review the final release changes, including the changelog and installation examples.
- [ ] Check that the release archives contain `LICENSE`, `NOTICE`, and the Markdown files linked from the README.
- [ ] Merge the verified release pull request only after explicit maintainer approval.
- [ ] After publication, download the release assets, check them against `SHA256SUMS`, and compare the release notes with the changelog entry.

For a bounded live check, run the following command against the default public repository or set `HYPOMNEMA_LIVE_REPO` to another small public repository. The test makes read-only GitHub requests and writes to a temporary Git repository.

```sh
HYPOMNEMA_LIVE_GITHUB_TEST=1 go test -v -count=1 ./internal/github -run TestLiveGitHubBoundedValidation
```

## Publish the Homebrew formula

The [Homebrew tap](https://github.com/curedbylethe/homebrew-tap) builds Hypomnema from the tagged source and installs `git-forge`.

1. Wait for the tag and release to appear on [GitHub Releases](https://github.com/curedbylethe/hypomnema/releases). Check that all five binaries and `SHA256SUMS` appear in the release assets.
2. Review the automated tap pull request for `Formula/hypomnema.rb`. Without `TAP_TOKEN`, open it manually. Check that the URL points to the new tag and the digest matches its source tarball. The binary archives have different digests.
3. Confirm the old bottle block is gone and wait for the tap test-bot jobs to pass.
4. Use the tap's `brew pr-pull` workflow to merge the formula and publish the new bottles. Check that the tap's `main` has the new source version and that the bottle assets match the formula's checksums.
5. From a separate installation, run `brew install curedbylethe/tap/hypomnema` and check that `git forge --version` reports the release version.
