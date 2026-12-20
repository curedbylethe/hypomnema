# #0007 Git for-each-ref omits dangling symbolic archive refs; known matching candidates may be absent from offline topology.

- 2026-12-20T09:09:12Z `issue`: Git for-each-ref omits dangling symbolic archive refs; known matching candidates may be absent from offline topology. [internal/gitstore/status_refs.go]
- 2026-12-20T09:12:33Z `fix`: Probe known counterpart names for dangling symbolic refs. TestStatusScopesExplicitArchive verifies the warning, unknown local comparison, and unchanged symbolic ref. [internal/gitstore/status_refs.go]
