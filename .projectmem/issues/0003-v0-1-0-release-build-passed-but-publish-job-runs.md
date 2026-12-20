# #0003 v0.1.0 release build passed, but publish job runs gh release create without a checkout or --repo and fails with fatal: not a git repository.

- 2026-12-20T08:22:48Z `issue`: v0.1.0 release build passed, but publish job runs gh release create without a checkout or --repo and fails with fatal: not a git repository. [.github/workflows/release.yml:93]
- 2026-12-20T08:23:30Z `attempt`: Downloaded tagged workflow artifacts and verified all five checksums, then retried release creation with explicit repository. GitHub returned HTTP 500. (failed)
- 2026-12-20T08:24:51Z `attempt`: Published all six verified workflow files with gh release create --repo --verify-tag, using tagged CHANGELOG text in place of generated notes. (worked)
