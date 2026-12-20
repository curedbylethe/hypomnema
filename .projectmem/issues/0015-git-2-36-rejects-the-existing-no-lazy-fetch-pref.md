# #0015 Git 2.36 rejects the existing --no-lazy-fetch prefix before symbolic-ref probes can run

- 2026-12-20T13:38:26Z `issue`: Git 2.36 rejects the existing --no-lazy-fetch prefix before symbolic-ref probes can run [internal/gitstore/git.go]
- 2026-12-20T13:47:20Z `attempt`: Retain --no-lazy-fetch on Git 2.45+ and deny Git transports on older versions. Git 2.36 opened repositories and passed named publication and status tests. (worked)
- 2026-12-20T13:47:20Z `fix`: Retain --no-lazy-fetch on Git 2.45+ and deny Git transports on older versions. Git 2.36 opened repositories and passed named publication and status tests.
