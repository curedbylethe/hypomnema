# #0005 GitHub #15: status ref override can report another archive's tips and sync state; offline archive inventory is missing.

- 2026-12-20T08:59:30Z `issue`: GitHub #15: status ref override can report another archive's tips and sync state; offline archive inventory is missing. [internal/gitstore/inspect.go]
- 2026-12-20T09:02:03Z `attempt`: Two-repository v1 fixture reproduced the mixed topology on the unmodified Status implementation. [internal/gitstore/status_refs_test.go] (worked)
- 2026-12-20T09:05:28Z `attempt`: Initial full race gate passed CLI, archive, and GitHub packages. Inventory regression expected only peer warnings and missed the fixture's manifest limitations. [internal/gitstore/status_refs_test.go] (partial)
- 2026-12-20T09:07:46Z `attempt`: Scoped explicit status by branch and repository identity, added offline inventory and tests. The full race suite and Go vet passed. [internal/gitstore/status_refs.go] (worked)
- 2026-12-20T09:12:44Z `fix`: Scope explicit status to matching branch and repository-ID peers; add offline text and JSON inventory. Same-slug regression and clone-without-remote E2E pass in full race suite and vet. [internal/gitstore/status_refs.go]
