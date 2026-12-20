# #0011 Prepared transaction cancellation can leave a selected archive lock when Git is killed before it handles abort

- 2026-12-20T09:27:34Z `issue`: Prepared transaction cancellation can leave a selected archive lock when Git is killed before it handles abort [internal/gitstore/publish.go]
- 2026-12-20T09:28:32Z `attempt`: Set update-ref cancellation to close stdin before the bounded kill fallback. The selected publication guard passed three race-enabled runs, including cancellation followed by successful ref operations without deleting locks. (worked)
- 2026-12-20T09:29:00Z `fix`: Close update-ref stdin on cancellation and let Git abort prepared work before the bounded kill fallback. Three race-enabled named publication regression runs passed. [internal/gitstore/publish.go]
