# #0012 Named archive diagnostics can recommend a bare sync command that would update the default history

- 2026-12-20T09:30:46Z `issue`: Named archive diagnostics can recommend a bare sync command that would update the default history [cmd/git-forge/main.go]
- 2026-12-20T09:31:38Z `attempt`: Freshness and review coverage guidance now tells operators to retain archive and source selection. The CLI regression passes for named status and verify after an incremental sync, and tests the selected ref in creation disclosure. (worked)
- 2026-12-20T09:32:21Z `fix`: Named status and verify now keep archive and source selection in full-sync guidance. TestE2EIndependentNamedArchives and TestCLIArchiveSyncFullAndGuards passed. The creation disclosure also reports the actual published ref. [cmd/git-forge/main.go]
