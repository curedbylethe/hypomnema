# #0013 Migration guide push can include unreviewed annotated tags when push.followTags is enabled

- 2026-12-20T09:49:12Z `issue`: Migration guide push can include unreviewed annotated tags when push.followTags is enabled [docs/user-guide.md:368]
- 2026-12-20T09:50:05Z `attempt`: With push.followTags enabled, a disposable Git dry-run included an annotated tag. Adding --no-follow-tags reduced the push to the intended branch. [docs/user-guide.md] (worked)
- 2026-12-20T09:50:33Z `fix`: Documented --no-follow-tags on explicit cutover pushes. TestE2EOfflineMigrationRecovery proves no tag is published with push.followTags enabled. Race suite and vet pass. [docs/user-guide.md]
