# Repository Workflow Overlay

## Tracker

- Forge: GitHub (`curedbylethe/hypomnema`)
- Labels: `enhancement`, `bug`, `documentation`
- Priority mapping: `P0`–`P3`

## Verification

- Gate: `go test -race -count=1 ./... && go vet ./...`
- Fast loop: `go test ./...`
- Outside gate: none

## Review rules

- Zero third-party Go dependencies (standard library only).
- Never modify source refs, `HEAD`, working tree files, `.git/index`, `.git/config`, or hooks.
- Never invoke a shell for Git commands; pass explicit argv and allowlisted environment.
- Reject hostile inherited Git environment variables before discovery.
- Enforce strict UTF-8 and recursive duplicate-key JSON checks.
- Render archived Markdown transcripts safely (escape HTML, neutralize remote/reference images, strip dangerous link schemes, demote headings, close unclosed fences, strip bidi/control characters).

## Docs

- `README.md`
- `docs/archive-contract.md`
- `docs/storage-engine.md`
- `docs/decisions.md`
- Prose feedback: Vale, Engentic baseline

## Design

- Design: none

## Conventions

- Branch prefixes: `feat/`, `fix/`, `docs/`, `chore/`
- Commit style: Conventional Commits (`feat`, `fix`, `test`, `docs`, `chore`)

## Release methodology

Only maintainers run the [release procedure](../docs/releasing.md#prepare-a-release). Agents may assess readiness. Do not start a release, edit generated notes, create tags or publish packages.

1. Confirm `RELEASE_TOKEN` has contents and pull requests write access to Hypomnema. For automatic formula updates, configure a separate `TAP_TOKEN` with those permissions on the tap only.
2. On `main`, open **Actions > Release Prep**. Preview with `dry_run` enabled. Choose `patch` (default), `minor`, `major` or an exact version. Tags supply the current version.
3. Run again without `dry_run` to open a release PR. Check the version selected by release-it, changelog entries rendered by git-cliff and the [release checklist](../docs/releasing.md#release-checklist). Merge only after approval and passing checks.
4. Confirm the merge triggers a tag and GoReleaser publishes five reproducible archives. Verify the downloads against `SHA256SUMS`, check attestations and compare notes to the changelog. Review the tap PR when enabled.
5. For failures, correct the cause and rerun only failed jobs in the original merge or tag run. Never move a published tag.

## Pull request writing

Use a user-facing title. Include release details under `## Release notes`. Describe breaking changes under `## Breaking changes` and upgrade steps under `## Migration`. Labels group entries without deciding the version. For internal changes only, use `<!-- changelog:skip -->` in the body. Never combine that marker with breaking changes.
