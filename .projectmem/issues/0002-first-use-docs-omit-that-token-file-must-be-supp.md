# #0002 First-use docs omit that --token-file must be supplied again for sync, so token-file users can hit ErrAccessDowngraded.

- 2026-12-20T08:10:05Z `issue`: First-use docs omit that --token-file must be supplied again for sync, so token-file users can hit ErrAccessDowngraded. [README.md:45]
- 2026-12-20T08:10:15Z `attempt`: Documented per-run --token-file use for archive, sync, and sync --full in the README and authentication guide. Vale passed. (worked)
- 2026-12-20T08:11:01Z `fix`: Independent reread verified both guides now require --token-file on each archive and sync invocation, including sync --full, matching CLI credential resolution.
