# Architectural Decisions

## D-1: In-repository orphan `forge-history` branch

- **Decision:** Store archive history on an independent orphan branch `refs/heads/forge-history` inside the source Git repository (0-parent root, 1-parent linear chain). Require explicit `--acknowledge-disclosure` before creating a new root.
- **Rejected alternatives:**
  - Separate private bare Git store per source: breaks portability alongside source history and ordinary clones.
  - Custom `refs/forge/history` namespace: complicates ordinary browsing and cloning while still traveling on mirrors and `git bundle --all`.
- **Consequences:** Hypomnema never initiates publication, installs hooks, or edits push config. Users control sharing explicitly and receive read-only push-risk warnings.

## D-2: Complete, safely rendered Markdown conversation transcripts

- **Decision:** Generate complete, deterministically sanitized Markdown conversation transcripts in `README.md`, `issues/<N>/README.md`, and `pulls/<N>/README.md` while keeping canonical JSON as the single machine-readable representation.
- **Rationale and deviation:** Compact link-only navigation pages reduce tree size, but complete transcripts let readers inspect full discussions and inline threads offline using ordinary Git without opening dozens of JSON files.
- **Safeguards:** Sanitization strips bidi/control characters, escapes HTML, neutralizes remote and reference images, neutralizes reference link definitions, strips dangerous link schemes (including multi-line links), demotes ATX headings, sizes inline code-span backtick delimiters past embedded runs, auto-closes unclosed fences, and expands diff-hunk fences. Automated search targets `*.json`. Verification checks generated Markdown byte-for-byte.

## D-3: Go standard library only with embedded JSON Schema 2020-12

- **Decision:** Use Go standard library packages only. Embed JSON Schema 2020-12 files under `schemas/1/` and implement structural, relational, UTF-8, recursive duplicate-key, and additive-field checks directly in Go.
- **Rejected alternatives:** Third-party JSON Schema validators and embedded Git libraries (`go-git`, `libgit2`), which add external dependencies and weaken fidelity with installed Git hooks, ref backends, and config.
- **Consequences:** Small, auditable binary with fast builds and zero external dependency risk.

## D-4: Core PR schema projected from list fields

- **Decision:** Define the core `pull_request` schema from PR list fields without volatile detail-only fields (`merged`, `merged_by`, `mergeable`, `mergeable_state`, `rebaseable`, line/file stats). Preserve `merged_at`, nullable `head.repo`, and distinct `provider.issue_id`.
- **Rejected alternatives:** Requiring individual PR detail calls during full scans, which multiplies request cost and introduces volatile fields that trigger unnecessary commits.
- **Consequences:** List and detail projections share one canonical schema without opportunistic fields disappearing on refresh.

## D-5: Installed Git plumbing with strict environment isolation

- **Decision:** Write blobs with `git hash-object -w --no-filters --stdin-paths`, build trees bottom-up with depth-batched `git mktree -z --batch` reusing unchanged subtree OIDs, commit with `git commit-tree`, and publish via conditional `git update-ref --no-deref --stdin` with hostile-env rejection, allowlisted child env, prepared-state rechecks, and conservative recovery.
- **Rejected alternatives:** Checkout/index/stash workflows (risk mutating user state), per-file `hash-object` calls (high startup overhead), auto-deleting `.lock` files, or disabling hooks (bypasses repository policy).
- **Consequences:** Source refs, `HEAD`, index, working tree, and config remain untouched. Named config hooks, filesystem hooks, and commit signing policies remain enforced.
