# #0021 Migration recovery helpers fail the parent test from a subtest goroutine

- 2026-12-20T13:39:19Z `issue`: Migration recovery helpers fail the parent test from a subtest goroutine [cmd/git-forge/e2e_test.go]
- 2026-12-20T13:49:50Z `attempt`: Pass the current testing.T to migration helpers. Forced full-clone failure moved from the parent test to the full-clone subtest. The bundle sibling still ran and passed. (worked)
- 2026-12-20T13:49:50Z `fix`: Pass the current testing.T to migration helpers. Forced full-clone failure moved from the parent test to the full-clone subtest. The bundle sibling still ran and passed.
