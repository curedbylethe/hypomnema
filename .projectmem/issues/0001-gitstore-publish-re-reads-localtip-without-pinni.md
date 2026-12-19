# #0001 gitstore.Publish re-reads localTip without pinning the parent loaded before long network crawls

- 2026-12-19T20:48:57Z `issue`: gitstore.Publish re-reads localTip without pinning the parent loaded before long network crawls [internal/gitstore/publish.go:55]
- 2026-12-19T20:49:05Z `fix`: Added ExpectedParentOID *string to PublishOptions; fails closed with ErrConcurrentModification when archive tip moves mid-crawl (verified in TestExpectedParentOIDRemoteURLAndLoadSnapshot and TestAdversarialRateLimitsRetriesCancellationAndConcurrentTip) [internal/gitstore/publish.go:55]
