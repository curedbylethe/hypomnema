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
