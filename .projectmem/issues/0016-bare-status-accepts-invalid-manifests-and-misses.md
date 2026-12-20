# #0016 Bare status accepts invalid manifests and misses nested remote names

- 2026-12-20T13:39:18Z `issue`: Bare status accepts invalid manifests and misses nested remote names [internal/gitstore/inspect.go]
- 2026-12-20T13:47:21Z `attempt`: Validate the manifest in bare status and enumerate nested tracking remote prefixes. TestStatusScopesExplicitArchive and TestStatusRejectsIncompleteManifest pass. (worked)
- 2026-12-20T13:47:22Z `fix`: Validate the manifest in bare status and enumerate nested tracking remote prefixes. TestStatusScopesExplicitArchive and TestStatusRejectsIncompleteManifest pass.
