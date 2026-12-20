# #0009 Status probes recursively follow symbolic cycles and abort the report instead of marking the configured peer invalid.

- 2026-12-20T09:13:20Z `issue`: Status probes recursively follow symbolic cycles and abort the report instead of marking the configured peer invalid. [internal/gitstore/status_refs.go]
- 2026-12-20T09:15:08Z `attempt`: Reproduced exit 128 from a configured tracking ref cycle, then passed focused status regression by reading the direct symbolic target only in inventory probes. [internal/gitstore/status_refs.go] (worked)
- 2026-12-20T09:16:51Z `fix`: Use a non-recursive symbolic-ref query in status probes while existing ownership callers retain recursive behavior. Cycle regression, full race suite, and vet pass at 78bf4d4. [internal/gitstore/status_refs.go]
