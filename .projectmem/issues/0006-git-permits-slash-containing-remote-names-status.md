# #0006 Git permits slash-containing remote names; status currently misclassifies their named archive tracking refs.

- 2026-12-20T09:08:35Z `issue`: Git permits slash-containing remote names; status currently misclassifies their named archive tracking refs. [internal/gitstore/status_refs.go]
- 2026-12-20T09:12:30Z `fix`: Resolve configured remote prefixes before pairing tracking names. TestStatusScopesExplicitArchive verifies a slash-named remote compares with its local branch. [internal/gitstore/status_refs.go]
