# #0023 Git 2.36 rejects the ref transaction correctly but old hook stderr skips ErrHookRejected classification

- 2026-12-20T13:46:14Z `issue`: Git 2.36 rejects the ref transaction correctly but old hook stderr skips ErrHookRejected classification [internal/gitstore/publish.go]
- 2026-12-20T13:47:24Z `attempt`: Classify old Git's ref updates aborted by hook message as ErrHookRejected. Git 2.36 TestHookRejectionFilesystemAndNamedConfig filesystem subtest passed. (worked)
- 2026-12-20T13:47:25Z `fix`: Classify old Git's ref updates aborted by hook message as ErrHookRejected. Git 2.36 TestHookRejectionFilesystemAndNamedConfig filesystem subtest passed.
