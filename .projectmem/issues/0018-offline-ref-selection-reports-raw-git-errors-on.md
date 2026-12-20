# #0018 Offline ref selection reports raw Git errors on symbolic cycles

- 2026-12-20T13:39:19Z `issue`: Offline ref selection reports raw Git errors on symbolic cycles [internal/gitstore/inspect.go]
- 2026-12-20T13:47:22Z `attempt`: Use direct symbolic ref checks in offline selection and status. TestOfflineSelectionRejectsSymbolicCycles passed on current Git and Git 2.36. (worked)
- 2026-12-20T13:47:23Z `fix`: Use direct symbolic ref checks in offline selection and status. TestOfflineSelectionRejectsSymbolicCycles passed on current Git and Git 2.36.
