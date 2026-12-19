# hypomnema — plan

> Editable **intent** file: ideas + plans — what we *mean to do*.
> This is NOT the event log. `events.jsonl` -> `summary.md` records what
> *happened*; this file records what we *intend*. The AI reads it at
> session start and edits it directly (like `PROJECT_MAP.md`): add ideas
> and plans, check items off, move done work down to Shipped. Plans are
> never logged as events.

## Ideas
_Loose thoughts, not yet committed to._

## Active plans
_What we're working toward now._

## Next
- [ ] Optional PR patch acquisition (gated on base/head checks, binary/oversized guards, and retention policy)
- [ ] Additional forge providers (only after F3 round-trip and live endpoint verification)
- [ ] Resumable multi-window staging for very large repositories exceeding one quota window

## Someday / maybe
- [ ] GraphQL batching if measured review fan-out justifies independent nested pagination
- [ ] Edit history backfill and review thread resolution state

## Shipped
- [x] M0: Archive contract, v1 schemas, strict JSON codec, relational validation, and safe complete-transcript Markdown
- [x] M1: Isolated orphan-branch Git storage engine, adversarial storage tests, and offline `git-forge` CLI
- [x] M2: GitHub.com REST `2026-03-10` collector, source binding, read-only auth, pagination truncation recovery, rate-limit handling, and baseline archival
- [x] M3: Incremental synchronization, independent stream checkpoints, affected-parent refresh, newly enabled family backfill, rename/transfer/permission guards, full reconciliation with retention probes, `ExpectedParentOID` optimistic parent guard, and `git forge archive`/`sync`/`sync --full`
- [x] M4: User experience polish (structured help, flexible `inspect` flags, build version metadata, progress reporting, signal cancellation, pre-write disclosure with push-risk diagnostics, actionable hints, numeric item sorting, root labels/milestones catalog, edited timestamps, unconfirmed inline comments, distinct integrity/freshness/coverage/uncertainty/exclusion reporting, `remotes_diverged`, and full `docs/user-guide.md`)
- [x] M5: Production validation (follow-ups resolved, Windows env/path hardening, offline E2E failure/portability/incident tests, stale REST comment counter timeline corroboration, live validation on real GitHub repositories including `curedbylethe/poros`, reproducible 5-target release builds with `SHA256SUMS`, CI/release workflows, `CHANGELOG.md`, and `docs/releasing.md`; untagged v0.1.0 ready for maintainer review)
