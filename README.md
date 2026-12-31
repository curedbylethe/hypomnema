# Hypomnema

Keep GitHub.com issues and pull request discussions with the repository they belong to. Hypomnema preserves issue and pull request comments, submitted reviews, inline review comments, labels, and milestones on a local Git branch that defaults to `forge-history`. Read Markdown transcripts offline or search the JSON records with Git.

The archive has its own history. You can create and update it from your current branch without checking out `forge-history`.

## Install

Hypomnema runs as `git forge` and requires **Git 2.36 or later**. Check for an existing `git-forge` executable or `forge` alias before installing.

```sh
command -v git-forge
git config --get alias.forge
```

On macOS or Linux with Homebrew, install from the tap.

```sh
brew install curedbylethe/tap/hypomnema
git forge --version
```

The version line starts with `hypomnema git-forge`. For Windows, manual installs, or source builds, see the [installation guide](docs/user-guide.md#1-installation-and-collision-check).

## Archive a repository

Run these commands from a clone whose `origin` points to the GitHub.com repository you want to archive. For a private repository or a larger public repository, [set up a read-only token](docs/user-guide.md#2-authentication) first. If you use a token file, add `--token-file <path>` to every `archive` and `sync` command, including `sync --full`.

```sh
git forge status
```

Review the push risks in the output before you create the archive. Broad pushes, mirrors, and backups can copy `forge-history` and expose its entire history, including edited-away content. Hypomnema writes the archive locally.

If Git and Jujutsu share the repository, `status` reports `.jj` markers, exposure, and uncertainty. Write commands then require `--acknowledge-shared-repo-risk <full-ref>` for that exact ref and operation, in addition to disclosure acknowledgment. See [shared Jujutsu repository risk](docs/user-guide.md#shared-jujutsu-repository-risk).

```sh
git forge archive --acknowledge-disclosure
git forge verify
git show forge-history:README.md
```

`verify` checks the archive's integrity offline. The last command prints the archive index, which lists issues and pull requests with links to their transcripts.

## Update or browse the archive

Use `git forge sync` to collect recent changes. Run `git forge sync --full` periodically to revisit every pull request's reviews and check previously archived records missing from the current scan.

To collect discussions from a replacement repository or mirror, choose a separate archive name. This example uses a Git remote named `replacement`.

```sh
git forge archive --archive-name replacement --remote replacement --acknowledge-disclosure
git forge sync --archive-name replacement --remote replacement
git forge verify --ref refs/heads/forge-history-replacement
```

Each branch keeps its own GitHub repository ID and capture history. The verify command also works from an archive-only checkout of the named branch. Use the same name on every update. Changing a Git remote does not change the selected archive branch.

Use `git forge status --all` to inventory archive refs before moving them. Use `git forge status --ref <full-ref>` to check a single archive. Tracking refs show cached Git state. Status validates manifest metadata. The inventory includes the last capture window and coverage for each readable tip. Follow the [migration and offline recovery procedure](docs/user-guide.md#migration-and-offline-recovery) to transfer and verify every intended history.

Run `git forge diff` after a sync to compare the latest two captures offline. Use `git forge diff --pr 42` to focus on one discussion or `git forge diff --json` for automation. See [compare captures](docs/user-guide.md#compare-captures) for revision selection and coverage limits.

Use `git forge inspect list` to find items offline, then `git forge inspect issue <number>` or `git forge inspect pr <number>` to read one. You can also [browse and search with plain Git](docs/user-guide.md#5-offline-inspection-and-independent-discovery).

Hypomnema supports GitHub.com and archives the discussion and review data visible to your account. See [coverage and limitations](docs/github-sync.md#remaining-limitations) and [how to share an archive intentionally](docs/user-guide.md#7-disclosure-intentional-publication-and-clone-portability).

## Documentation

- [User guide](docs/user-guide.md) for authentication, sync, inspection, and troubleshooting.
- [Archive format](docs/archive-contract.md), [Git storage](docs/storage-engine.md), and [design decisions](docs/decisions.md) for contributors and tool authors.
- [Changelog](CHANGELOG.md) and [release guide](docs/releasing.md).

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
