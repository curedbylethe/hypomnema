# #0004 Homebrew test-bot builds the Hypomnema formula but strict audit rejects an explicit git dependency because Git is available through Homebrew.

- 2026-12-20T08:25:28Z `issue`: Homebrew test-bot builds the Hypomnema formula but strict audit rejects an explicit git dependency because Git is available through Homebrew. [Formula/hypomnema.rb:8]
- 2026-12-20T08:25:43Z `attempt`: Removed the redundant git dependency and added an installed-binary status check in a temporary Git repository. Fresh test-bot run pending. (partial)
- 2026-12-20T08:28:20Z `attempt`: Removing the dependency cleared Homebrew audit. Added status smoke failed because brew test exports GIT_CONFIG_GLOBAL, which Hypomnema correctly rejects. (partial)
- 2026-12-20T08:28:36Z `attempt`: Restored the version-only formula test because the Homebrew test environment intentionally injects Git configuration overrides. Kept the audit fix. (partial)
- 2026-12-20T08:33:38Z `fix`: Removed the explicit git dependency and retained the version check. Tap test-bot run 50601967961 passed audit, install, test, and bottle creation on macOS and Linux.
