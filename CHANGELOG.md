# Changelog

## 0.1.0

- Archive GitHub.com issues, pull requests, comments, submitted reviews, inline review comments, labels, and milestones in your local Git repository.
- Read Markdown transcripts or search versioned JSON records on the `forge-history` branch using plain Git.
- Collect recent changes with `git forge sync`. Run `git forge sync --full` to revisit all pull request reviews and check for missing records. The archive retains previously captured records when GitHub cannot confirm them.
- Inspect and verify archives offline, including archives available through a remote-tracking branch after a clone.
- Download binaries for macOS and Linux on ARM64 and x86-64, and for Windows on x86-64. Verify downloads against `SHA256SUMS`.

See the [user guide](docs/user-guide.md) for installation and operation, and the [GitHub collector guide](docs/github-sync.md#remaining-limitations) for archive coverage.
