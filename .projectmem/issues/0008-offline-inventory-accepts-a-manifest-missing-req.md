# #0008 Offline inventory accepts a manifest missing required coverage families and can report empty coverage as valid.

- 2026-12-20T09:09:42Z `issue`: Offline inventory accepts a manifest missing required coverage families and can report empty coverage as valid. [internal/archive/validate.go]
- 2026-12-20T09:12:39Z `fix`: Require and validate coverage families in ValidateManifest. TestStatusRejectsIncompleteManifest exercises explicit rejection and an invalid inventory row; full race and vet gate passes. [internal/archive/validate.go]
