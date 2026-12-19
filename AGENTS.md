# Repository Rules

- Use Go standard library packages only. Do not add third-party Go dependencies without approval.
- Verification gate: `go test -race -count=1 ./... && go vet ./...`
- Never touch source repository refs, `HEAD`, working tree files, `.git/index`, `.git/config`, or hooks from storage code.
- Never invoke a shell to execute Git. Always pass explicit arguments and use an allowlisted child environment.
- Fail closed on hostile inherited Git environment variables, symbolic archive refs, checked-out archive branches, unrelated branches, lock contention, hook rejection, and invalid or incomplete snapshots.
- Validate JSON with strict UTF-8 and recursive duplicate-key checks. Preserve additive unknown v1 fields on rewrite or fail closed.
- Keep archived content treated as untrusted input in generated Markdown transcripts.
- Update `README.md`, `docs/archive-contract.md`, `docs/storage-engine.md`, and `docs/decisions.md` in the same change when behavior or contracts change.
- Upstream hygiene: omit issue numbers from branch names and commit messages, and omit local paths or internal workflow names from commits, docs, issues, and pull requests.
