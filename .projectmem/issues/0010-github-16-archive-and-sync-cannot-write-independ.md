# #0010 GitHub #16: archive and sync cannot write independent v1 histories for replacement repositories or mirrors

- 2026-12-20T09:19:54Z `issue`: GitHub #16: archive and sync cannot write independent v1 histories for replacement repositories or mirrors [cmd/git-forge/main.go]
- 2026-12-20T09:25:15Z `attempt`: Scoped Git store selection and publication to the explicit name. CLI replacement baseline passed with an earlier GitHub clock and reused PR #42. Git tests passed for selected divergence, tracking seed, stale parent, checkout, hook rejection, and prepared cancellation. (worked)
- 2026-12-20T09:33:07Z `fix`: Named archive baseline and sync preserve independent v1 state under refs/heads/forge-history-<name>. The overlapping-PR/earlier-clock CLI test and selected Git safeguards pass; full race suite and vet pass at 23124c8. [cmd/git-forge/main.go]
