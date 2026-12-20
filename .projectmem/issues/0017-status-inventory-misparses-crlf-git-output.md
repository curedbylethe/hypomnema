# #0017 Status inventory misparses CRLF Git output

- 2026-12-20T13:39:18Z `issue`: Status inventory misparses CRLF Git output [internal/gitstore/status_refs.go]
- 2026-12-20T13:47:22Z `attempt`: Trim CRLF in status ref and remote output. TestStatusInventoryWithCRLF passed with CRLF-emitting Git shim. (worked)
- 2026-12-20T13:47:22Z `fix`: Trim CRLF in status ref and remote output. TestStatusInventoryWithCRLF passed with CRLF-emitting Git shim.
