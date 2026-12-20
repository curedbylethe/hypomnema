# #0022 Manual archive push examples can send annotated tags and guide intro names the wrong version

- 2026-12-20T13:39:19Z `issue`: Manual archive push examples can send annotated tags and guide intro names the wrong version [docs/user-guide.md]
- 2026-12-20T13:49:51Z `attempt`: Disable tag following in both single-archive push examples and remove the obsolete release number from the guide intro. Local push with push.followTags=true sent an annotated tag without the flag. The corrected command sent only the branch. (worked)
- 2026-12-20T13:49:52Z `fix`: Disable tag following in both single-archive push examples and remove the obsolete release number from the guide intro. Local push with push.followTags=true sent an annotated tag without the flag. The corrected command sent only the branch.
