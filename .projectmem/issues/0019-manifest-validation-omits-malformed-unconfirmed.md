# #0019 Manifest validation omits malformed unconfirmed entries

- 2026-12-20T13:39:19Z `issue`: Manifest validation omits malformed unconfirmed entries [internal/archive/validate.go]
- 2026-12-20T13:47:23Z `attempt`: Move unconfirmed entry metadata checks into ValidateManifest and keep path resolution in Snapshot.Validate. TestValidateManifestUnconfirmed passed for malformed timestamps, reason, evidence and duplicate paths. (worked)
- 2026-12-20T13:47:24Z `fix`: Move unconfirmed entry metadata checks into ValidateManifest and keep path resolution in Snapshot.Validate. TestValidateManifestUnconfirmed passed for malformed timestamps, reason, evidence and duplicate paths.
