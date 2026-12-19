package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/curedbylethe/hypomnema/internal/archive"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

const (
	// DefaultOverlapSeconds is the default incremental observation window overlap (5 minutes).
	DefaultOverlapSeconds = 300
	defaultProducerVer    = "0.1.0-dev"
)

// RunOptions configures baseline collection or synchronization.
type RunOptions struct {
	RepoSlug                     string
	ProducerVersion              string
	Full                         bool
	OverlapSeconds               int
	OverlapSecondsSet            bool
	AllowOwnerOrVisibilityChange bool
	ExcludeFamilies              []string
}

// ReconciliationSummary records absent-record probes and recoveries during reconciliation.
type ReconciliationSummary struct {
	Probed              int `json:"probed"`
	Recovered           int `json:"recovered"`
	Deleted410          int `json:"deleted_410"`
	Transferred301      int `json:"transferred_301"`
	Unavailable404      int `json:"unavailable_404"`
	AbsentLabels        int `json:"absent_labels"`
	RetainedUnconfirmed int `json:"retained_unconfirmed"`
	ClearedUnconfirmed  int `json:"cleared_unconfirmed"`
}

// RunResult returns the validated snapshot alongside metrics and reconciliation details.
type RunResult struct {
	Snapshot         *archive.Snapshot     `json:"-"`
	Stats            RequestStats          `json:"stats"`
	Origin           archive.Origin        `json:"origin"`
	ResolvedSlug     string                `json:"resolved_slug"`
	RenamedFrom      string                `json:"renamed_from,omitempty"`
	AutoPromotedFull bool                  `json:"auto_promoted_full,omitempty"`
	AffectedPRs      []int64               `json:"affected_prs,omitempty"`
	Reconciliation   ReconciliationSummary `json:"reconciliation"`
}

type runState struct {
	client *Client
	opts   RunOptions

	prevSnap         *archive.Snapshot
	fullMode         bool
	autoPromotedFull bool
	needsFull        map[string]bool
	excluded         map[string]bool

	repoID        string
	ownerID       string
	canonicalSlug string
	aliases       []string
	renamedFrom   string
	visibility    string
	features      archive.FeatureFlags
	prevFeatures  *archive.FeatureFlags
	accessClass   string

	runStart time.Time
	runEnd   time.Time
	overlap  time.Duration

	labels         map[string]archive.Label
	milestones     map[string]archive.Milestone
	issues         map[int64]archive.Issue
	pulls          map[int64]archive.PullRequest
	issueComments  map[string]archive.IssueComment
	reviews        map[string]archive.Review
	reviewComments map[string]archive.ReviewComment
	patches        map[int64][]byte
	unconfirmed    map[string]archive.UnconfirmedRecord

	seenPaths        map[string]bool
	prIssueIDs       map[int64]string
	issueMarkersPRs  map[int64]bool
	issueCommentCnt  map[int64]int
	prCommentCnt     map[int64]int
	affectedPRs      map[int64]bool
	pendingReviewIDs map[string]bool
	coverage                map[string]archive.FamilyCoverage
	reconciliation          ReconciliationSummary
	commentCountDiscrepancy bool
}

// CollectBaseline performs a full initial archive capture into a validated Snapshot.
func CollectBaseline(ctx context.Context, client *Client, opts RunOptions) (RunResult, error) {
	opts.Full = true
	return executeRun(ctx, client, nil, opts)
}

func executeRun(ctx context.Context, client *Client, prevSnap *archive.Snapshot, opts RunOptions) (RunResult, error) {
	if client == nil {
		return RunResult{}, fmt.Errorf("github client is required")
	}
	if _, _, err := ValidateSlug(opts.RepoSlug); err != nil {
		return RunResult{}, err
	}
	if opts.ProducerVersion == "" {
		opts.ProducerVersion = defaultProducerVer
	}
	if opts.OverlapSeconds < 0 {
		return RunResult{}, fmt.Errorf("overlap_seconds must be >= 0, got %d", opts.OverlapSeconds)
	}
	overlapSec := opts.OverlapSeconds
	if overlapSec == 0 && !opts.OverlapSecondsSet {
		overlapSec = DefaultOverlapSeconds
	}

	excluded := map[string]bool{"patches": true}
	for _, f := range opts.ExcludeFamilies {
		f = strings.TrimSpace(f)
		if f != "" {
			excluded[f] = true
		}
	}

	st := &runState{
		client:           client,
		opts:             opts,
		prevSnap:         prevSnap,
		fullMode:         prevSnap == nil || opts.Full,
		needsFull:        make(map[string]bool),
		excluded:         excluded,
		accessClass:      client.AccessClass(),
		overlap:          time.Duration(overlapSec) * time.Second,
		labels:           make(map[string]archive.Label),
		milestones:       make(map[string]archive.Milestone),
		issues:           make(map[int64]archive.Issue),
		pulls:            make(map[int64]archive.PullRequest),
		issueComments:    make(map[string]archive.IssueComment),
		reviews:          make(map[string]archive.Review),
		reviewComments:   make(map[string]archive.ReviewComment),
		patches:          make(map[int64][]byte),
		unconfirmed:      make(map[string]archive.UnconfirmedRecord),
		seenPaths:        make(map[string]bool),
		prIssueIDs:       make(map[int64]string),
		issueMarkersPRs:  make(map[int64]bool),
		issueCommentCnt:  make(map[int64]int),
		prCommentCnt:     make(map[int64]int),
		affectedPRs:      make(map[int64]bool),
		pendingReviewIDs: make(map[string]bool),
		coverage:         make(map[string]archive.FamilyCoverage),
	}

	if err := st.preflight(ctx); err != nil {
		return RunResult{}, err
	}
	st.seedFromPrev()

	if err := st.collectAll(ctx); err != nil {
		return RunResult{}, err
	}
	if err := st.postflight(ctx); err != nil {
		return RunResult{}, err
	}

	snap, err := st.buildSnapshot()
	if err != nil {
		return RunResult{}, err
	}

	affected := sortedKeysInt64(st.affectedPRs)
	return RunResult{
		Snapshot:         snap,
		Stats:            client.Stats(),
		Origin:           snap.Manifest.Origin,
		ResolvedSlug:     st.canonicalSlug,
		RenamedFrom:      st.renamedFrom,
		AutoPromotedFull: st.autoPromotedFull,
		AffectedPRs:      affected,
		Reconciliation:   st.reconciliation,
	}, nil
}

func (s *runState) preflight(ctx context.Context) error {
	repo, meta, err := s.client.GetRepository(ctx, s.opts.RepoSlug)
	if err != nil {
		return err
	}
	if _, _, err := ValidateSlug(repo.FullName); err != nil {
		return fmt.Errorf("invalid repository full_name %q: %w", repo.FullName, err)
	}
	if err := archive.ValidateNativeID(repo.ID.String()); err != nil {
		return fmt.Errorf("invalid repository id: %w", err)
	}
	if err := archive.ValidateNativeID(repo.Owner.ID.String()); err != nil {
		return fmt.Errorf("invalid repository owner id: %w", err)
	}

	if meta.HasTime {
		s.runStart = meta.ServerTime.UTC().Truncate(time.Second)
	} else {
		s.runStart = s.client.now().UTC().Truncate(time.Second)
	}

	s.repoID = repo.ID.String()
	s.ownerID = repo.Owner.ID.String()
	s.canonicalSlug = repo.FullName
	s.visibility = MapVisibility(repo)
	s.features = MapFeatureFlags(repo)
	s.client.emit(ProgressEvent{
		Family:  "repo",
		Phase:   "preflight",
		Message: fmt.Sprintf("resolved %s (id=%s, visibility=%s, has_issues=%t, has_pull_requests=%t)", s.canonicalSlug, s.repoID, s.visibility, s.features.HasIssues, s.features.HasPullRequests),
	})

	if s.prevSnap != nil {
		prevOrigin := s.prevSnap.Manifest.Origin
		if prevOrigin.Provider != ProviderName || prevOrigin.Instance != DefaultInstance {
			return fmt.Errorf("%w: existing origin %s/%s != %s/%s",
				gitstore.ErrOriginMismatch, prevOrigin.Provider, prevOrigin.Instance, ProviderName, DefaultInstance)
		}
		if prevOrigin.RepositoryID != s.repoID {
			return fmt.Errorf("%w: repository_id %s != %s (slug %s -> %s)",
				gitstore.ErrOriginMismatch, prevOrigin.RepositoryID, s.repoID, prevOrigin.Slug, s.canonicalSlug)
		}
		if prevOrigin.OwnerID != s.ownerID && !s.opts.AllowOwnerOrVisibilityChange {
			return fmt.Errorf("%w: owner_id changed from %s to %s",
				gitstore.ErrReauthorizationRequired, prevOrigin.OwnerID, s.ownerID)
		}
		if prevOrigin.Visibility != s.visibility && !s.opts.AllowOwnerOrVisibilityChange {
			return fmt.Errorf("%w: visibility changed from %s to %s",
				gitstore.ErrReauthorizationRequired, prevOrigin.Visibility, s.visibility)
		}

		s.aliases = mergeAliases(prevOrigin.Aliases, prevOrigin.Slug, s.canonicalSlug)
		if prevOrigin.Slug != s.canonicalSlug {
			s.renamedFrom = prevOrigin.Slug
		}
		pf := s.prevSnap.Manifest.Access.Features
		s.prevFeatures = &pf
		if (pf.HasIssues && !s.features.HasIssues) || (pf.HasPullRequests && !s.features.HasPullRequests) {
			s.fullMode = true
		}
		if !pf.HasIssues && s.features.HasIssues {
			s.needsFull["issues"] = true
			s.needsFull["issue_comments"] = true
		}
		if !pf.HasPullRequests && s.features.HasPullRequests {
			s.needsFull["pulls"] = true
			s.needsFull["reviews"] = true
			s.needsFull["review_comments"] = true
			s.needsFull["issue_comments"] = true
		}

		// Check server clock has not moved behind any previously persisted checkpoint.
		for fam, cov := range s.prevSnap.Manifest.Coverage {
			if cov.Checkpoint == nil {
				continue
			}
			cp, err := time.Parse(time.RFC3339, *cov.Checkpoint)
			if err != nil {
				return fmt.Errorf("%w: invalid prior checkpoint for %s: %v", ErrClockAnomaly, fam, err)
			}
			if s.runStart.Before(cp.UTC()) {
				return fmt.Errorf("%w: server time %s precedes %s checkpoint %s",
					ErrClockAnomaly, s.runStart.Format(time.RFC3339), fam, cp.UTC().Format(time.RFC3339))
			}
		}

		// Access class transitions: downgrade fails closed; upgrade promotes to full scan.
		prevClass := s.prevSnap.Manifest.Access.Class
		if prevClass == "authenticated" && s.accessClass == "anonymous" {
			return fmt.Errorf("%w: archive requires authenticated access", ErrAccessDowngraded)
		}
		if (prevClass == "anonymous" || prevClass == "fixture") && s.accessClass == "authenticated" {
			s.autoPromotedFull = true
			s.fullMode = true
		}

		// Detect newly enabled or previously excluded families requiring full backfill.
		for _, fam := range []string{"labels", "milestones", "issues", "pulls", "issue_comments", "reviews", "review_comments"} {
			if s.excluded[fam] {
				continue
			}
			cov, ok := s.prevSnap.Manifest.Coverage[fam]
			if !ok || cov.Mode == "excluded" || (cov.Checkpoint == nil && cov.LastFull == nil) {
				s.needsFull[fam] = true
			}
		}
	}
	return nil
}

func (s *runState) seedFromPrev() {
	if s.prevSnap == nil {
		return
	}
	for _, l := range s.prevSnap.Labels {
		s.labels[l.ID] = l
	}
	for _, m := range s.prevSnap.Milestones {
		s.milestones[m.ID] = m
	}
	for _, iss := range s.prevSnap.Issues {
		s.issues[iss.Number] = iss
	}
	for _, pr := range s.prevSnap.PullRequests {
		s.pulls[pr.Number] = pr
		s.prIssueIDs[pr.Number] = pr.Provider.IssueID
	}
	for _, c := range s.prevSnap.IssueComments {
		s.issueComments[c.ID] = c
	}
	for _, r := range s.prevSnap.Reviews {
		s.reviews[r.ID] = r
	}
	for _, rc := range s.prevSnap.ReviewComments {
		s.reviewComments[rc.ID] = rc
	}
	for num, data := range s.prevSnap.Patches {
		s.patches[num] = append([]byte(nil), data...)
	}
	for _, u := range s.prevSnap.Manifest.Unconfirmed {
		s.unconfirmed[u.Path] = u
	}
}

func (s *runState) collectAll(ctx context.Context) error {
	runStartStr := s.runStart.Format(time.RFC3339)

	// 1. Labels (always full-list when enabled; no documented since filter).
	if err := s.collectLabels(ctx, runStartStr); err != nil {
		return err
	}
	// 2. Milestones (always full-list when enabled; no documented since filter).
	if err := s.collectMilestones(ctx, runStartStr); err != nil {
		return err
	}
	// 3. Issues & PR markers (never skip /issues when has_issues=false).
	issuesStreamPages, err := s.collectIssues(ctx, runStartStr)
	if err != nil {
		return err
	}
	// 4. Full PR list when in full mode or newly enabled.
	if s.fullMode || s.needsFull["pulls"] {
		if err := s.collectPullsFull(ctx, runStartStr); err != nil {
			return err
		}
	}
	// 5. Ordinary issue & PR comments.
	issueCommentsPages, err := s.collectIssueComments(ctx, runStartStr)
	if err != nil {
		return err
	}
	// 6. Inline PR review comments.
	reviewCommentsPages, err := s.collectReviewComments(ctx, runStartStr)
	if err != nil {
		return err
	}
	// 7. Catch-up pass on multi-page full runs to shrink mutable-pagination race windows.
	if s.fullMode && (issuesStreamPages > 1 || issueCommentsPages > 1 || reviewCommentsPages > 1) {
		if err := s.runCatchUp(ctx); err != nil {
			return err
		}
	}
	// 8. Incremental PR detail hydration for affected PRs.
	if !s.fullMode && !s.needsFull["pulls"] && !s.excluded["pulls"] {
		if err := s.collectPullsAffected(ctx, runStartStr); err != nil {
			return err
		}
	}
	// 9. Reviews (full scan on full/backfill, affected parents on incremental).
	if err := s.collectReviews(ctx, runStartStr); err != nil {
		return err
	}
	// 10. Remove inline review comments attached to PENDING reviews (and replies to them).
	s.prunePendingReviewComments()
	// 11. Recover any missing inline reply root/siblings after pending filtering.
	if !s.excluded["review_comments"] {
		if err := s.repairMissingReplyTargets(ctx); err != nil {
			return err
		}
		s.prunePendingReviewComments()
	}
	// 12. Reconcile absent records for every family scanned in full mode.
	if s.prevSnap != nil {
		if err := s.reconcileAbsentRecords(ctx, runStartStr); err != nil {
			return err
		}
		// Re-prune in case probePull observed a PENDING review tied to an inline comment.
		s.prunePendingReviewComments()
		s.clearObservedUnconfirmed()
	}
	// 13. Check feature disablement with unexplained loss on full reconciliation.
	if s.fullMode {
		if err := s.checkFeatureDisableLoss(); err != nil {
			return err
		}
	}
	// 14. Ensure patches coverage entry is set honestly (metadata-only profile).
	s.coverage["patches"] = archive.FamilyCoverage{
		Mode:            "excluded",
		Stored:          len(s.patches),
		RecoveredGaps:   0,
		ExclusionReason: strPtr("metadata_only_profile"),
	}
	return nil
}

func (s *runState) collectLabels(ctx context.Context, runStartStr string) error {
	if s.excluded["labels"] {
		s.coverage["labels"] = archive.FamilyCoverage{
			Mode:            "excluded",
			Stored:          len(s.labels),
			ExclusionReason: strPtr("excluded_by_options"),
		}
		return nil
	}
	u := s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/labels?per_page=%d", s.client.perPage))
	res, err := paginateSimple[LabelDTO](ctx, s.client, "labels", u, s.repoID, s.canonicalSlug, s.aliases)
	if err != nil {
		return err
	}
	for _, dto := range res.Items {
		rec := MapLabel(dto)
		if prev, ok := s.labels[rec.ID]; ok {
			rec.Extra = cloneExtra(prev.Extra)
		}
		s.labels[rec.ID] = rec
		s.seenPaths[archive.LabelPath(rec.ID)] = true
	}
	seen := len(res.Items)
	s.coverage["labels"] = archive.FamilyCoverage{
		Mode:          "full",
		Checkpoint:    strPtr(runStartStr),
		LastFull:      strPtr(runStartStr),
		Pages:         intPtr(res.Pages),
		Seen:          intPtr(seen),
		Stored:        len(s.labels),
		RecoveredGaps: 0,
	}
	s.client.emit(ProgressEvent{
		Family:  "labels",
		Phase:   "done",
		Message: fmt.Sprintf("collected %d label(s) across %d page(s)", seen, res.Pages),
	})
	return nil
}

func (s *runState) collectMilestones(ctx context.Context, runStartStr string) error {
	if s.excluded["milestones"] {
		s.coverage["milestones"] = archive.FamilyCoverage{
			Mode:            "excluded",
			Stored:          len(s.milestones),
			ExclusionReason: strPtr("excluded_by_options"),
		}
		return nil
	}
	u := s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/milestones?state=all&per_page=%d", s.client.perPage))
	res, err := paginateSimple[MilestoneDTO](ctx, s.client, "milestones", u, s.repoID, s.canonicalSlug, s.aliases)
	if err != nil {
		return err
	}
	for _, dto := range res.Items {
		rec, err := MapMilestone(dto)
		if err != nil {
			return err
		}
		if prev, ok := s.milestones[rec.ID]; ok {
			rec.Extra = cloneExtra(prev.Extra)
		}
		s.milestones[rec.ID] = rec
		s.seenPaths[archive.MilestonePath(rec.ID)] = true
	}
	seen := len(res.Items)
	s.coverage["milestones"] = archive.FamilyCoverage{
		Mode:          "full",
		Checkpoint:    strPtr(runStartStr),
		LastFull:      strPtr(runStartStr),
		Pages:         intPtr(res.Pages),
		Seen:          intPtr(seen),
		Stored:        len(s.milestones),
		RecoveredGaps: 0,
	}
	s.client.emit(ProgressEvent{
		Family:  "milestones",
		Phase:   "done",
		Message: fmt.Sprintf("collected %d milestone(s) across %d page(s)", seen, res.Pages),
	})
	return nil
}

func (s *runState) collectIssues(ctx context.Context, runStartStr string) (int, error) {
	if s.excluded["issues"] {
		s.coverage["issues"] = archive.FamilyCoverage{
			Mode:            "excluded",
			Stored:          len(s.issues),
			ExclusionReason: strPtr("excluded_by_options"),
		}
		return 0, nil
	}
	isFull := s.fullMode || s.needsFull["issues"]
	var fromStr *string
	base := fmt.Sprintf("/issues?state=all&sort=updated&direction=asc&per_page=%d", s.client.perPage)
	if !isFull {
		since, err := s.computeSince("issues")
		if err != nil {
			return 0, err
		}
		fs := since.Format(time.RFC3339)
		fromStr = &fs
		base += "&since=" + url.QueryEscape(fs)
	}

	res, err := paginateUpdatedStream(ctx, s.client, s.issueStreamOptions(s.client.repoURL(s.canonicalSlug, base)))
	if err != nil {
		return 0, err
	}
	for _, dto := range res.Items {
		if err := s.ingestIssueDTO(dto); err != nil {
			return 0, err
		}
	}

	mode := "since"
	var lastFull *string
	if isFull {
		mode = "full"
		lastFull = strPtr(runStartStr)
	} else {
		lastFull = s.prevLastFull("issues")
	}
	seen := res.Seen
	s.coverage["issues"] = archive.FamilyCoverage{
		Mode:          mode,
		From:          fromStr,
		Checkpoint:    strPtr(runStartStr),
		LastFull:      lastFull,
		Pages:         intPtr(res.Pages),
		Seen:          intPtr(seen),
		Stored:        len(s.issues),
		RecoveredGaps: res.RecoveredGaps,
	}
	s.client.emit(ProgressEvent{
		Family:  "issues",
		Phase:   "done",
		Message: fmt.Sprintf("collected %d issue/PR row(s) across %d page(s) (mode=%s, gaps=%d)", seen, res.Pages, mode, res.RecoveredGaps),
	})
	return res.Pages, nil
}

func (s *runState) ingestIssueDTO(dto IssueDTO) error {
	s.mergeEmbeddedCatalog(dto.Labels, dto.Milestone)
	if dto.PullRequest != nil {
		s.prIssueIDs[dto.Number] = dto.ID.String()
		s.issueMarkersPRs[dto.Number] = true
		s.prCommentCnt[dto.Number] = dto.Comments
		s.affectedPRs[dto.Number] = true
		return nil
	}
	rec, err := MapIssue(dto)
	if err != nil {
		return err
	}
	if prev, ok := s.issues[rec.Number]; ok {
		rec.Extra = cloneExtra(prev.Extra)
	}
	s.issues[rec.Number] = rec
	s.issueCommentCnt[rec.Number] = dto.Comments
	s.seenPaths[archive.IssueRecordPath(rec.Number)] = true
	return nil
}

func (s *runState) collectPullsFull(ctx context.Context, runStartStr string) error {
	if s.excluded["pulls"] {
		s.coverage["pulls"] = archive.FamilyCoverage{
			Mode:            "excluded",
			Stored:          len(s.pulls),
			ExclusionReason: strPtr("excluded_by_options"),
		}
		return nil
	}
	u := s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/pulls?state=all&per_page=%d", s.client.perPage))
	res, err := paginateSimple[PullRequestDTO](ctx, s.client, "pulls", u, s.repoID, s.canonicalSlug, s.aliases)
	if err != nil {
		return err
	}
	recovered := 0
	listedNums := make(map[int64]bool, len(res.Items))
	for _, dto := range res.Items {
		listedNums[dto.Number] = true
		s.mergeEmbeddedCatalog(dto.Labels, dto.Milestone)
		issueID, err := s.ensurePRIssueID(ctx, dto.Number)
		if err != nil {
			return err
		}
		if err := s.ingestPullDTO(dto, issueID); err != nil {
			return err
		}
	}

	// Cross-check PR membership against /issues PR markers.
	for _, prNum := range sortedKeysInt64(s.issueMarkersPRs) {
		if listedNums[prNum] {
			continue
		}
		dto, found, err := s.fetchPullDetailOptional(ctx, prNum)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		s.mergeEmbeddedCatalog(dto.Labels, dto.Milestone)
		if err := s.ingestPullDTO(dto, s.prIssueIDs[prNum]); err != nil {
			return err
		}
		recovered++
	}

	seen := len(res.Items) + recovered
	s.coverage["pulls"] = archive.FamilyCoverage{
		Mode:          "full",
		Checkpoint:    strPtr(runStartStr),
		LastFull:      strPtr(runStartStr),
		Pages:         intPtr(res.Pages),
		Seen:          intPtr(seen),
		Stored:        len(s.pulls),
		RecoveredGaps: recovered,
	}
	s.client.emit(ProgressEvent{
		Family:  "pulls",
		Phase:   "done",
		Message: fmt.Sprintf("collected %d pull request(s) across %d page(s) (recovered=%d)", seen, res.Pages, recovered),
	})
	return nil
}

func (s *runState) collectPullsAffected(ctx context.Context, runStartStr string) error {
	nums := sortedKeysInt64(s.affectedPRs)
	pages := 0
	for _, prNum := range nums {
		dto, found, err := s.fetchPullDetailOptional(ctx, prNum)
		if err != nil {
			return err
		}
		pages++
		if !found {
			// Delta absence carries no deletion meaning; retain existing record if any.
			continue
		}
		s.mergeEmbeddedCatalog(dto.Labels, dto.Milestone)
		issueID, err := s.ensurePRIssueID(ctx, prNum)
		if err != nil {
			return err
		}
		if err := s.ingestPullDTO(dto, issueID); err != nil {
			return err
		}
	}
	fromStr, err := s.computeSinceOpt("pulls")
	if err != nil {
		return err
	}
	seen := len(nums)
	ps := len(nums)
	kp := len(s.pulls)
	s.coverage["pulls"] = archive.FamilyCoverage{
		Mode:                 "affected_parents",
		From:                 fromStr,
		Checkpoint:           strPtr(runStartStr),
		LastFull:             s.prevLastFull("pulls"),
		Pages:                intPtr(pages),
		Seen:                 intPtr(seen),
		Stored:               len(s.pulls),
		ParentsScanned:       intPtr(ps),
		ScannedParentNumbers: nums,
		KnownParents:         intPtr(kp),
		RecoveredGaps:        0,
	}
	return nil
}

func (s *runState) ingestPullDTO(dto PullRequestDTO, issueID string) error {
	rec, err := MapPullRequest(dto, issueID)
	if err != nil {
		return err
	}
	if prev, ok := s.pulls[rec.Number]; ok {
		rec.Extra = cloneExtra(prev.Extra)
		if prev.Provider.Patch != nil {
			patchMeta := *prev.Provider.Patch
			if patchMeta.BaseSHA != rec.Base.SHA || patchMeta.HeadSHA != rec.Head.SHA {
				patchMeta.State = "stale"
			}
			rec.Provider.Patch = &patchMeta
		}
	}
	s.pulls[rec.Number] = rec
	s.prIssueIDs[rec.Number] = issueID
	s.seenPaths[archive.PullRecordPath(rec.Number)] = true
	return nil
}

func (s *runState) collectIssueComments(ctx context.Context, runStartStr string) (int, error) {
	if s.excluded["issue_comments"] {
		s.coverage["issue_comments"] = archive.FamilyCoverage{
			Mode:            "excluded",
			Stored:          len(s.issueComments),
			ExclusionReason: strPtr("excluded_by_options"),
		}
		return 0, nil
	}
	isFull := s.fullMode || s.needsFull["issue_comments"]
	var fromStr *string
	base := fmt.Sprintf("/issues/comments?sort=updated&direction=asc&per_page=%d", s.client.perPage)
	if !isFull {
		since, err := s.computeSince("issue_comments")
		if err != nil {
			return 0, err
		}
		fs := since.Format(time.RFC3339)
		fromStr = &fs
		base += "&since=" + url.QueryEscape(fs)
	}
	res, err := paginateUpdatedStream(ctx, s.client, s.issueCommentStreamOptions(s.client.repoURL(s.canonicalSlug, base)))
	if err != nil {
		return 0, err
	}

	recovered := res.RecoveredGaps
	for _, dto := range res.Items {
		if err := s.ingestIssueCommentDTO(ctx, dto); err != nil {
			return 0, err
		}
	}

	// Cross-check per-parent comment counts to detect and repair mutable-page omissions.
	countParentComments := func() map[int64]int {
		counts := make(map[int64]int)
		for _, c := range s.issueComments {
			if s.fullMode {
				if p, err := archive.IssueCommentPath(c.Parent.Kind, c.Parent.Number, c.ID); err == nil && !s.seenPaths[p] {
					continue
				}
			}
			counts[c.Parent.Number]++
		}
		return counts
	}
	countsByParent := countParentComments()
	var shortParents []int64
	for num, want := range s.issueCommentCnt {
		if countsByParent[num] < want {
			shortParents = append(shortParents, num)
		}
	}
	for num, want := range s.prCommentCnt {
		if countsByParent[num] < want {
			shortParents = append(shortParents, num)
		}
	}
	sort.Slice(shortParents, func(i, j int) bool { return shortParents[i] < shortParents[j] })
	seenSet := make(map[int64]bool)
	extraPages := 0
	var repairedParents []int64
	repairLastPageLen := make(map[int64]int)
	for _, num := range shortParents {
		if seenSet[num] {
			continue
		}
		seenSet[num] = true
		repairedParents = append(repairedParents, num)
		pRes, pErr := paginateSimple[IssueCommentDTO](
			ctx, s.client, "issue_comments",
			s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues/%d/comments?per_page=%d", num, s.client.perPage)),
			s.repoID, s.canonicalSlug, s.aliases,
		)
		if pErr != nil {
			return 0, pErr
		}
		extraPages += pRes.Pages
		repairLastPageLen[num] = pRes.LastPageLen
		for _, dto := range pRes.Items {
			id := dto.ID.String()
			_, existed := s.issueComments[id]
			if err := s.ingestIssueCommentDTO(ctx, dto); err != nil {
				return 0, err
			}
			if !existed {
				recovered++
			}
		}
	}
	if len(repairedParents) > 0 {
		countsByParent = countParentComments()
		for _, num := range repairedParents {
			want, isIssue := s.issueCommentCnt[num]
			if !isIssue {
				want = s.prCommentCnt[num]
			}
			if countsByParent[num] >= want {
				continue
			}
			refreshed, err := s.refreshParentCommentCount(ctx, num, isIssue)
			if err != nil {
				return 0, fmt.Errorf("refresh expected comment count for parent #%d: %w", num, err)
			}
			extraPages++
			if isIssue {
				s.issueCommentCnt[num] = refreshed
			} else {
				s.prCommentCnt[num] = refreshed
			}
			if countsByParent[num] < refreshed {
				if repairLastPageLen[num] >= s.client.perPage {
					return 0, fmt.Errorf("%w: issue_comments parent #%d expected %d comments, found %d after capped per-parent repair", ErrPaginationTruncated, num, refreshed, countsByParent[num])
				}
				tPages, tErr := s.corroborateCommentDeficitViaTimeline(ctx, num, isIssue)
				extraPages += tPages
				if tErr != nil {
					return 0, fmt.Errorf("%w: issue_comments parent #%d expected %d comments, found %d after per-parent repair (%v)", ErrPaginationTruncated, num, refreshed, countsByParent[num], tErr)
				}
				s.commentCountDiscrepancy = true
				s.client.emit(ProgressEvent{
					Family:  "issue_comments",
					Phase:   "discrepancy",
					Message: fmt.Sprintf("parent #%d reported %d comment(s), but /comments and /timeline both expose %d", num, refreshed, countsByParent[num]),
				})
			}
		}
	}

	mode := "since"
	var lastFull *string
	if isFull {
		mode = "full"
		lastFull = strPtr(runStartStr)
	} else {
		lastFull = s.prevLastFull("issue_comments")
	}
	totalPages := res.Pages + extraPages
	seen := res.Seen
	s.coverage["issue_comments"] = archive.FamilyCoverage{
		Mode:          mode,
		From:          fromStr,
		Checkpoint:    strPtr(runStartStr),
		LastFull:      lastFull,
		Pages:         intPtr(totalPages),
		Seen:          intPtr(seen),
		Stored:        len(s.issueComments),
		RecoveredGaps: recovered,
	}
	s.client.emit(ProgressEvent{
		Family:  "issue_comments",
		Phase:   "done",
		Message: fmt.Sprintf("collected %d ordinary comment(s) across %d page(s) (mode=%s, gaps=%d)", seen, res.Pages, mode, recovered),
	})
	return res.Pages, nil
}

func (s *runState) ingestIssueCommentDTO(ctx context.Context, dto IssueCommentDTO) error {
	parentNum, err := ParseParentURL(dto.IssueURL, s.client.baseURLStr, s.repoID, s.canonicalSlug, s.aliases, "issues")
	if err != nil {
		return fmt.Errorf("issue_comment %s: %w", dto.ID, err)
	}
	parent, err := s.resolveIssueOrPRParent(ctx, parentNum)
	if err != nil {
		return fmt.Errorf("issue_comment %s parent #%d: %w", dto.ID, parentNum, err)
	}
	rec, err := MapIssueComment(dto, parent)
	if err != nil {
		return err
	}
	if prev, ok := s.issueComments[rec.ID]; ok {
		rec.Extra = cloneExtra(prev.Extra)
	}
	s.issueComments[rec.ID] = rec
	p, err := archive.IssueCommentPath(rec.Parent.Kind, rec.Parent.Number, rec.ID)
	if err != nil {
		return err
	}
	s.seenPaths[p] = true
	if parent.Kind == archive.KindPullRequest {
		s.affectedPRs[parent.Number] = true
	}
	return nil
}

func (s *runState) collectReviewComments(ctx context.Context, runStartStr string) (int, error) {
	if s.excluded["review_comments"] {
		s.coverage["review_comments"] = archive.FamilyCoverage{
			Mode:            "excluded",
			Stored:          len(s.reviewComments),
			ExclusionReason: strPtr("excluded_by_options"),
		}
		return 0, nil
	}
	isFull := s.fullMode || s.needsFull["review_comments"]
	var fromStr *string
	base := fmt.Sprintf("/pulls/comments?sort=updated&direction=asc&per_page=%d", s.client.perPage)
	if !isFull {
		since, err := s.computeSince("review_comments")
		if err != nil {
			return 0, err
		}
		fs := since.Format(time.RFC3339)
		fromStr = &fs
		base += "&since=" + url.QueryEscape(fs)
	}
	res, err := paginateUpdatedStream(ctx, s.client, s.reviewCommentStreamOptions(s.client.repoURL(s.canonicalSlug, base)))
	if err != nil {
		return 0, err
	}

	for _, dto := range res.Items {
		if err := s.ingestReviewCommentDTO(ctx, dto); err != nil {
			return 0, err
		}
	}

	mode := "since"
	var lastFull *string
	if isFull {
		mode = "full"
		lastFull = strPtr(runStartStr)
	} else {
		lastFull = s.prevLastFull("review_comments")
	}
	seen := res.Seen
	s.coverage["review_comments"] = archive.FamilyCoverage{
		Mode:          mode,
		From:          fromStr,
		Checkpoint:    strPtr(runStartStr),
		LastFull:      lastFull,
		Pages:         intPtr(res.Pages),
		Seen:          intPtr(seen),
		Stored:        len(s.reviewComments),
		RecoveredGaps: res.RecoveredGaps,
	}
	s.client.emit(ProgressEvent{
		Family:  "review_comments",
		Phase:   "done",
		Message: fmt.Sprintf("collected %d inline comment(s) across %d page(s) (mode=%s, gaps=%d)", seen, res.Pages, mode, res.RecoveredGaps),
	})
	return res.Pages, nil
}

func (s *runState) ingestReviewCommentDTO(ctx context.Context, dto ReviewCommentDTO) error {
	prNum, err := ParseParentURL(dto.PullRequestURL, s.client.baseURLStr, s.repoID, s.canonicalSlug, s.aliases, "pulls")
	if err != nil {
		return fmt.Errorf("review_comment %s: %w", dto.ID, err)
	}
	s.affectedPRs[prNum] = true
	pr, ok := s.pulls[prNum]
	if !ok {
		prDTO, found, err := s.fetchPullDetailOptional(ctx, prNum)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("review_comment %s references unavailable PR #%d", dto.ID, prNum)
		}
		s.mergeEmbeddedCatalog(prDTO.Labels, prDTO.Milestone)
		issueID, err := s.ensurePRIssueID(ctx, prNum)
		if err != nil {
			return err
		}
		if err := s.ingestPullDTO(prDTO, issueID); err != nil {
			return err
		}
		pr = s.pulls[prNum]
	}
	parent := archive.ParentRef{Kind: archive.KindPullRequest, Number: pr.Number, ID: pr.ID}
	rec, err := MapReviewComment(dto, parent)
	if err != nil {
		return err
	}
	if prev, exists := s.reviewComments[rec.ID]; exists {
		rec.Extra = cloneExtra(prev.Extra)
	}
	s.reviewComments[rec.ID] = rec
	s.seenPaths[archive.PullReviewCommentPath(rec.Parent.Number, rec.ID)] = true
	return nil
}

func (s *runState) runCatchUp(ctx context.Context) error {
	since := url.QueryEscape(s.runStart.Add(-s.overlap).UTC().Format(time.RFC3339))
	s.client.emit(ProgressEvent{
		Family:  "catch_up",
		Phase:   "start",
		Message: fmt.Sprintf("running post-crawl catch-up from %s", s.runStart.Add(-s.overlap).UTC().Format(time.RFC3339)),
	})
	if !s.excluded["issues"] {
		res, err := paginateUpdatedStream(ctx, s.client, s.issueStreamOptions(s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues?state=all&sort=updated&direction=asc&per_page=%d&since=%s", s.client.perPage, since))))
		if err != nil {
			return err
		}
		for _, dto := range res.Items {
			if err := s.ingestIssueDTO(dto); err != nil {
				return err
			}
		}
		cov := s.coverage["issues"]
		p := ptrVal(cov.Pages) + res.Pages
		cov.Pages = &p
		cov.Stored = len(s.issues)
		s.coverage["issues"] = cov
	}
	if !s.excluded["issue_comments"] {
		res, err := paginateUpdatedStream(ctx, s.client, s.issueCommentStreamOptions(s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues/comments?sort=updated&direction=asc&per_page=%d&since=%s", s.client.perPage, since))))
		if err != nil {
			return err
		}
		for _, dto := range res.Items {
			if err := s.ingestIssueCommentDTO(ctx, dto); err != nil {
				return err
			}
		}
		cov := s.coverage["issue_comments"]
		p := ptrVal(cov.Pages) + res.Pages
		cov.Pages = &p
		cov.Stored = len(s.issueComments)
		s.coverage["issue_comments"] = cov
	}
	if !s.excluded["review_comments"] {
		res, err := paginateUpdatedStream(ctx, s.client, s.reviewCommentStreamOptions(s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/pulls/comments?sort=updated&direction=asc&per_page=%d&since=%s", s.client.perPage, since))))
		if err != nil {
			return err
		}
		for _, dto := range res.Items {
			if err := s.ingestReviewCommentDTO(ctx, dto); err != nil {
				return err
			}
		}
		cov := s.coverage["review_comments"]
		p := ptrVal(cov.Pages) + res.Pages
		cov.Pages = &p
		cov.Stored = len(s.reviewComments)
		s.coverage["review_comments"] = cov
	}
	// Ensure any PR discovered during catch-up is hydrated before reviews run.
	for _, prNum := range sortedKeysInt64(s.affectedPRs) {
		if _, ok := s.pulls[prNum]; ok {
			continue
		}
		prDTO, found, err := s.fetchPullDetailOptional(ctx, prNum)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		s.mergeEmbeddedCatalog(prDTO.Labels, prDTO.Milestone)
		issueID, err := s.ensurePRIssueID(ctx, prNum)
		if err != nil {
			return err
		}
		if err := s.ingestPullDTO(prDTO, issueID); err != nil {
			return err
		}
	}
	return nil
}

func (s *runState) collectReviews(ctx context.Context, runStartStr string) error {
	if s.excluded["reviews"] {
		s.coverage["reviews"] = archive.FamilyCoverage{
			Mode:            "excluded",
			Stored:          len(s.reviews),
			ExclusionReason: strPtr("excluded_by_options"),
		}
		return nil
	}
	isFull := s.fullMode || s.needsFull["reviews"]
	var targets []int64
	if isFull {
		filterObserved := (s.fullMode || s.needsFull["pulls"]) && !s.excluded["pulls"]
		for prNum := range s.pulls {
			if !filterObserved || s.seenPaths[archive.PullRecordPath(prNum)] {
				targets = append(targets, prNum)
			}
		}
		sort.Slice(targets, func(i, j int) bool { return targets[i] < targets[j] })
	} else {
		for prNum := range s.affectedPRs {
			if _, ok := s.pulls[prNum]; ok && s.seenPaths[archive.PullRecordPath(prNum)] {
				targets = append(targets, prNum)
			}
		}
		sort.Slice(targets, func(i, j int) bool { return targets[i] < targets[j] })
	}

	s.client.emit(ProgressEvent{
		Family:  "reviews",
		Phase:   "enumerate",
		Message: fmt.Sprintf("scanning reviews for %d observed pull request(s) (estimated >= %d calls)", len(targets), len(targets)),
		Total:   len(targets),
	})

	totalPages := 0
	totalSeen := 0
	for i, prNum := range targets {
		pr := s.pulls[prNum]
		u := s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/pulls/%d/reviews?per_page=%d", prNum, s.client.perPage))
		res, err := paginateSimple[ReviewDTO](ctx, s.client, "reviews", u, s.repoID, s.canonicalSlug, s.aliases)
		if err != nil {
			return err
		}
		totalPages += res.Pages
		parent := archive.ParentRef{Kind: archive.KindPullRequest, Number: pr.Number, ID: pr.ID}
		for _, dto := range res.Items {
			if dto.State == "PENDING" {
				s.pendingReviewIDs[dto.ID.String()] = true
				continue
			}
			rec, err := MapReview(dto, parent)
			if err != nil {
				return err
			}
			if prev, ok := s.reviews[rec.ID]; ok {
				rec.Extra = cloneExtra(prev.Extra)
			}
			s.reviews[rec.ID] = rec
			s.seenPaths[archive.PullReviewPath(rec.Parent.Number, rec.ID)] = true
			totalSeen++
		}
		if (i+1)%25 == 0 || i+1 == len(targets) {
			s.client.emit(ProgressEvent{
				Family:  "reviews",
				Phase:   "progress",
				Message: fmt.Sprintf("scanned reviews for %d/%d pull requests", i+1, len(targets)),
				Current: i + 1,
				Total:   len(targets),
			})
		}
	}

	mode := "affected_parents"
	var cp *string
	var lastFull *string
	if isFull {
		mode = "full"
		cp = strPtr(runStartStr)
		lastFull = strPtr(runStartStr)
	} else {
		lastFull = s.prevLastFull("reviews")
	}
	ps := len(targets)
	kp := len(s.pulls)
	s.coverage["reviews"] = archive.FamilyCoverage{
		Mode:                 mode,
		Checkpoint:           cp,
		LastFull:             lastFull,
		Pages:                intPtr(totalPages),
		Seen:                 intPtr(totalSeen),
		Stored:               len(s.reviews),
		ParentsScanned:       intPtr(ps),
		ScannedParentNumbers: targets,
		KnownParents:         intPtr(kp),
		RecoveredGaps:        0,
	}
	return nil
}

func (s *runState) prunePendingReviewComments() {
	if len(s.pendingReviewIDs) == 0 {
		return
	}
	removed := make(map[string]bool)
	for id, rc := range s.reviewComments {
		if rc.ReviewID != nil && s.pendingReviewIDs[*rc.ReviewID] {
			delete(s.reviewComments, id)
			delete(s.seenPaths, archive.PullReviewCommentPath(rc.Parent.Number, id))
			removed[id] = true
		}
	}
	// Transitively remove replies attached to any removed pending review comment.
	changed := len(removed) > 0
	for changed {
		changed = false
		for id, rc := range s.reviewComments {
			if rc.InReplyToID != nil && removed[*rc.InReplyToID] {
				delete(s.reviewComments, id)
				delete(s.seenPaths, archive.PullReviewCommentPath(rc.Parent.Number, id))
				removed[id] = true
				changed = true
			}
		}
	}
	if cov, ok := s.coverage["review_comments"]; ok {
		cov.Stored = len(s.reviewComments)
		s.coverage["review_comments"] = cov
	}
}

func (s *runState) repairMissingReplyTargets(ctx context.Context) error {
	needPRs := make(map[int64]bool)
	for _, rc := range s.reviewComments {
		if rc.InReplyToID != nil {
			if _, ok := s.reviewComments[*rc.InReplyToID]; !ok {
				needPRs[rc.Parent.Number] = true
			}
		}
	}
	if len(needPRs) == 0 {
		return nil
	}
	cov := s.coverage["review_comments"]
	for _, prNum := range sortedKeysInt64(needPRs) {
		res, err := paginateSimple[ReviewCommentDTO](
			ctx, s.client, "review_comments",
			s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/pulls/%d/comments?per_page=%d", prNum, s.client.perPage)),
			s.repoID, s.canonicalSlug, s.aliases,
		)
		if err != nil {
			return err
		}
		p := ptrVal(cov.Pages) + res.Pages
		cov.Pages = &p
		for _, dto := range res.Items {
			id := dto.ID.String()
			_, existed := s.reviewComments[id]
			if err := s.ingestReviewCommentDTO(ctx, dto); err != nil {
				return err
			}
			if !existed {
				cov.RecoveredGaps++
			}
		}
	}
	cov.Stored = len(s.reviewComments)
	s.coverage["review_comments"] = cov
	return nil
}

func (s *runState) postflight(ctx context.Context) error {
	repo, meta, err := s.client.GetRepository(ctx, s.canonicalSlug)
	if err != nil {
		return err
	}
	if repo.ID.String() != s.repoID {
		return fmt.Errorf("%w: repository_id changed mid-run from %s to %s",
			gitstore.ErrOriginMismatch, s.repoID, repo.ID.String())
	}
	if repo.Owner.ID.String() != s.ownerID && !s.opts.AllowOwnerOrVisibilityChange {
		return fmt.Errorf("%w: owner_id changed mid-run from %s to %s",
			gitstore.ErrReauthorizationRequired, s.ownerID, repo.Owner.ID.String())
	}
	vis := MapVisibility(repo)
	if vis != s.visibility && !s.opts.AllowOwnerOrVisibilityChange {
		return fmt.Errorf("%w: visibility changed mid-run from %s to %s",
			gitstore.ErrReauthorizationRequired, s.visibility, vis)
	}
	if repo.FullName != s.canonicalSlug {
		if _, _, err := ValidateSlug(repo.FullName); err != nil {
			return fmt.Errorf("invalid repository full_name %q on postflight: %w", repo.FullName, err)
		}
		s.aliases = mergeAliases(s.aliases, s.canonicalSlug, repo.FullName)
		if s.renamedFrom == "" {
			s.renamedFrom = s.canonicalSlug
		}
		s.canonicalSlug = repo.FullName
	}
	newFeatures := MapFeatureFlags(repo)
	if newFeatures != s.features {
		return fmt.Errorf("%w: repository feature flags changed mid-run from %+v to %+v", ErrFeatureFlagsChanged, s.features, newFeatures)
	}
	s.ownerID = repo.Owner.ID.String()
	s.visibility = vis
	s.features = newFeatures

	if meta.HasTime {
		s.runEnd = meta.ServerTime.UTC().Truncate(time.Second)
	} else {
		s.runEnd = s.client.now().UTC().Truncate(time.Second)
	}
	if s.runEnd.Before(s.runStart) {
		return fmt.Errorf("%w: server time moved backwards from %s to %s",
			ErrClockAnomaly, s.runStart.Format(time.RFC3339), s.runEnd.Format(time.RFC3339))
	}
	s.client.emit(ProgressEvent{
		Family:  "repo",
		Phase:   "postflight",
		Message: fmt.Sprintf("verified %s identity and feature flags", s.canonicalSlug),
	})
	return nil
}

func (s *runState) buildSnapshot() (*archive.Snapshot, error) {
	// Ensure stored counts reflect final maps (after pending pruning and reconciliation repairs).
	counts := map[string]int{
		"labels":          len(s.labels),
		"milestones":      len(s.milestones),
		"issues":          len(s.issues),
		"pulls":           len(s.pulls),
		"issue_comments":  len(s.issueComments),
		"reviews":         len(s.reviews),
		"review_comments": len(s.reviewComments),
		"patches":         len(s.patches),
	}
	for fam, cnt := range counts {
		if cov, ok := s.coverage[fam]; ok {
			cov.Stored = cnt
			s.coverage[fam] = cov
		}
	}

	limitations := []string{"no_edit_backfill", "no_thread_resolution", "non_atomic_remote_scan"}
	if rc, ok := s.coverage["reviews"]; ok && rc.Mode == "affected_parents" && ptrVal(rc.ParentsScanned) < ptrVal(rc.KnownParents) {
		limitations = append(limitations, "partial_review_coverage_since_last_full")
	}
	carryDiscrepancy := false
	if (!s.fullMode || s.excluded["issue_comments"]) && s.prevSnap != nil {
		for _, l := range s.prevSnap.Manifest.Limitations {
			if l == "provider_comment_count_discrepancy" {
				carryDiscrepancy = true
				break
			}
		}
	}
	if s.commentCountDiscrepancy || carryDiscrepancy {
		limitations = append(limitations, "provider_comment_count_discrepancy")
	}
	sort.Strings(limitations)

	unconf := make([]archive.UnconfirmedRecord, 0, len(s.unconfirmed))
	for _, u := range s.unconfirmed {
		unconf = append(unconf, u)
	}
	s.reconciliation.RetainedUnconfirmed = len(unconf)

	var manifestExtra map[string]json.RawMessage
	if s.prevSnap != nil {
		manifestExtra = cloneExtra(s.prevSnap.Manifest.Extra)
	}
	runMode := "incremental"
	if s.fullMode {
		runMode = "full"
	}

	snap := &archive.Snapshot{
		Manifest: archive.Manifest{
			FormatVersion: archive.FormatVersion,
			Producer: archive.Producer{
				Name:    archive.DefaultProducerName,
				Version: s.opts.ProducerVersion,
			},
			Origin: archive.Origin{
				Provider:     ProviderName,
				Instance:     DefaultInstance,
				RepositoryID: s.repoID,
				OwnerID:      s.ownerID,
				Slug:         s.canonicalSlug,
				Aliases:      append([]string(nil), s.aliases...),
				Visibility:   s.visibility,
			},
			APIVersion: PinnedAPIVersion,
			Access: archive.AccessContext{
				Class:    s.accessClass,
				Features: s.features,
			},
			Run: archive.RunWindow{
				Mode:           runMode,
				Start:          s.runStart.Format(time.RFC3339),
				End:            s.runEnd.Format(time.RFC3339),
				OverlapSeconds: int(s.overlap.Seconds()),
			},
			Coverage:    s.coverage,
			Unconfirmed: unconf,
			Limitations: limitations,
			Markdown:    archive.MarkdownConfig{Mode: archive.MarkdownModeCompleteTranscript},
			Extra:       manifestExtra,
		},
		Patches: s.patches,
	}

	for _, l := range s.labels {
		snap.Labels = append(snap.Labels, l)
	}
	for _, m := range s.milestones {
		snap.Milestones = append(snap.Milestones, m)
	}
	for _, iss := range s.issues {
		snap.Issues = append(snap.Issues, iss)
	}
	for _, pr := range s.pulls {
		snap.PullRequests = append(snap.PullRequests, pr)
	}
	for _, c := range s.issueComments {
		snap.IssueComments = append(snap.IssueComments, c)
	}
	for _, r := range s.reviews {
		snap.Reviews = append(snap.Reviews, r)
	}
	for _, rc := range s.reviewComments {
		snap.ReviewComments = append(snap.ReviewComments, rc)
	}

	snap.Canonicalize()
	if err := snap.Validate(); err != nil {
		return nil, err
	}
	return snap, nil
}

func (s *runState) issueStreamOptions(initialURL string) StreamOptions[IssueDTO] {
	return StreamOptions[IssueDTO]{
		Family:        "issues",
		InitialURL:    initialURL,
		RepoID:        s.repoID,
		CanonicalSlug: s.canonicalSlug,
		Aliases:       s.aliases,
		BuildWindowURL: func(since time.Time) string {
			return s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues?state=all&sort=updated&direction=asc&per_page=%d&since=%s", s.client.perPage, url.QueryEscape(since.UTC().Format(time.RFC3339))))
		},
		ProbeDescending: func(ctx context.Context) ([]IssueDTO, error) {
			return getArrayPage[IssueDTO](ctx, s.client, "issues", s.client.repoURL(s.canonicalSlug, "/issues?state=all&sort=updated&direction=desc&per_page=1"))
		},
		ItemID:        func(d IssueDTO) string { return d.ID.String() },
		ItemUpdatedAt: func(d IssueDTO) (time.Time, error) { return time.Parse(time.RFC3339Nano, d.UpdatedAt) },
		ItemDigest:    func(d IssueDTO) (string, error) { return canonicalDigest(d) },
		ResolveConflict: func(ctx context.Context, item IssueDTO) (IssueDTO, bool, error) {
			var dto IssueDTO
			_, err := s.client.getSingleDTO(ctx, "issues", s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues/%d", item.Number)), &dto)
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrGone) {
				return IssueDTO{}, false, nil
			}
			if err != nil {
				return IssueDTO{}, false, err
			}
			return dto, true, nil
		},
	}
}

func (s *runState) issueCommentStreamOptions(initialURL string) StreamOptions[IssueCommentDTO] {
	return StreamOptions[IssueCommentDTO]{
		Family:        "issue_comments",
		InitialURL:    initialURL,
		RepoID:        s.repoID,
		CanonicalSlug: s.canonicalSlug,
		Aliases:       s.aliases,
		BuildWindowURL: func(since time.Time) string {
			return s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues/comments?sort=updated&direction=asc&per_page=%d&since=%s", s.client.perPage, url.QueryEscape(since.UTC().Format(time.RFC3339))))
		},
		ProbeDescending: func(ctx context.Context) ([]IssueCommentDTO, error) {
			return getArrayPage[IssueCommentDTO](ctx, s.client, "issue_comments", s.client.repoURL(s.canonicalSlug, "/issues/comments?sort=updated&direction=desc&per_page=1"))
		},
		ItemID:        func(d IssueCommentDTO) string { return d.ID.String() },
		ItemUpdatedAt: func(d IssueCommentDTO) (time.Time, error) { return time.Parse(time.RFC3339Nano, d.UpdatedAt) },
		ItemDigest:    func(d IssueCommentDTO) (string, error) { return canonicalDigest(d) },
		ResolveConflict: func(ctx context.Context, item IssueCommentDTO) (IssueCommentDTO, bool, error) {
			var dto IssueCommentDTO
			_, err := s.client.getSingleDTO(ctx, "issue_comments", s.client.repoURL(s.canonicalSlug, "/issues/comments/"+item.ID.String()), &dto)
			if errors.Is(err, ErrNotFound) {
				return IssueCommentDTO{}, false, nil
			}
			if err != nil {
				return IssueCommentDTO{}, false, err
			}
			return dto, true, nil
		},
	}
}

func (s *runState) reviewCommentStreamOptions(initialURL string) StreamOptions[ReviewCommentDTO] {
	return StreamOptions[ReviewCommentDTO]{
		Family:        "review_comments",
		InitialURL:    initialURL,
		RepoID:        s.repoID,
		CanonicalSlug: s.canonicalSlug,
		Aliases:       s.aliases,
		BuildWindowURL: func(since time.Time) string {
			return s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/pulls/comments?sort=updated&direction=asc&per_page=%d&since=%s", s.client.perPage, url.QueryEscape(since.UTC().Format(time.RFC3339))))
		},
		ProbeDescending: func(ctx context.Context) ([]ReviewCommentDTO, error) {
			return getArrayPage[ReviewCommentDTO](ctx, s.client, "review_comments", s.client.repoURL(s.canonicalSlug, "/pulls/comments?sort=updated&direction=desc&per_page=1"))
		},
		ItemID:        func(d ReviewCommentDTO) string { return d.ID.String() },
		ItemUpdatedAt: func(d ReviewCommentDTO) (time.Time, error) { return time.Parse(time.RFC3339Nano, d.UpdatedAt) },
		ItemDigest:    func(d ReviewCommentDTO) (string, error) { return canonicalDigest(d) },
		ResolveConflict: func(ctx context.Context, item ReviewCommentDTO) (ReviewCommentDTO, bool, error) {
			var dto ReviewCommentDTO
			_, err := s.client.getSingleDTO(ctx, "review_comments", s.client.repoURL(s.canonicalSlug, "/pulls/comments/"+item.ID.String()), &dto)
			if errors.Is(err, ErrNotFound) {
				return ReviewCommentDTO{}, false, nil
			}
			if err != nil {
				return ReviewCommentDTO{}, false, err
			}
			return dto, true, nil
		},
	}
}

func (s *runState) resolveIssueOrPRParent(ctx context.Context, num int64) (archive.ParentRef, error) {
	if pr, ok := s.pulls[num]; ok {
		return archive.ParentRef{Kind: archive.KindPullRequest, Number: pr.Number, ID: pr.ID}, nil
	}
	if iss, ok := s.issues[num]; ok {
		return archive.ParentRef{Kind: archive.KindIssue, Number: iss.Number, ID: iss.ID}, nil
	}
	if s.issueMarkersPRs[num] {
		prDTO, found, err := s.fetchPullDetailOptional(ctx, num)
		if err != nil {
			return archive.ParentRef{}, err
		}
		if !found {
			return archive.ParentRef{}, fmt.Errorf("PR #%d unavailable", num)
		}
		s.mergeEmbeddedCatalog(prDTO.Labels, prDTO.Milestone)
		if err := s.ingestPullDTO(prDTO, s.prIssueIDs[num]); err != nil {
			return archive.ParentRef{}, err
		}
		pr := s.pulls[num]
		return archive.ParentRef{Kind: archive.KindPullRequest, Number: pr.Number, ID: pr.ID}, nil
	}

	// Hydrate unknown parent created mid-run via GET /issues/{N}.
	var dto IssueDTO
	_, err := s.client.getSingleDTO(ctx, "issues", s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues/%d", num)), &dto)
	if err != nil {
		return archive.ParentRef{}, err
	}
	if err := s.ingestIssueDTO(dto); err != nil {
		return archive.ParentRef{}, err
	}
	if dto.PullRequest != nil {
		prDTO, found, err := s.fetchPullDetailOptional(ctx, num)
		if err != nil {
			return archive.ParentRef{}, err
		}
		if !found {
			return archive.ParentRef{}, fmt.Errorf("PR #%d unavailable", num)
		}
		s.mergeEmbeddedCatalog(prDTO.Labels, prDTO.Milestone)
		if err := s.ingestPullDTO(prDTO, dto.ID.String()); err != nil {
			return archive.ParentRef{}, err
		}
		pr := s.pulls[num]
		return archive.ParentRef{Kind: archive.KindPullRequest, Number: pr.Number, ID: pr.ID}, nil
	}
	iss := s.issues[num]
	return archive.ParentRef{Kind: archive.KindIssue, Number: iss.Number, ID: iss.ID}, nil
}

func (s *runState) ensurePRIssueID(ctx context.Context, prNum int64) (string, error) {
	if id, ok := s.prIssueIDs[prNum]; ok && id != "" {
		return id, nil
	}
	var dto IssueDTO
	_, err := s.client.getSingleDTO(ctx, "issues", s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues/%d", prNum)), &dto)
	if err != nil {
		return "", fmt.Errorf("resolve provider.issue_id for PR #%d: %w", prNum, err)
	}
	id := dto.ID.String()
	s.prIssueIDs[prNum] = id
	return id, nil
}

func (s *runState) fetchPullDetailOptional(ctx context.Context, prNum int64) (PullRequestDTO, bool, error) {
	var dto PullRequestDTO
	_, err := s.client.getSingleDTO(ctx, "pulls", s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/pulls/%d", prNum)), &dto)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrGone) {
		return PullRequestDTO{}, false, nil
	}
	if err != nil {
		return PullRequestDTO{}, false, err
	}
	return dto, true, nil
}

func (s *runState) mergeEmbeddedCatalog(labels []LabelDTO, ms *MilestoneDTO) {
	for _, ld := range labels {
		if ld.ID == "" || strings.TrimSpace(ld.Name) == "" || strings.TrimSpace(ld.Color) == "" {
			continue
		}
		id := ld.ID.String()
		if _, exists := s.labels[id]; !exists {
			s.labels[id] = MapLabel(ld)
		}
	}
	if ms != nil && ms.ID != "" && ms.Number > 0 {
		id := ms.ID.String()
		if _, exists := s.milestones[id]; !exists {
			if mapped, err := MapMilestone(*ms); err == nil {
				s.milestones[id] = mapped
			}
		}
	}
}

func (s *runState) computeSince(fam string) (time.Time, error) {
	cov, ok := s.prevSnap.Manifest.Coverage[fam]
	if !ok || cov.Checkpoint == nil {
		return time.Time{}, fmt.Errorf("missing prior checkpoint for %s", fam)
	}
	cp, err := time.Parse(time.RFC3339, *cov.Checkpoint)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid prior checkpoint for %s: %w", fam, err)
	}
	since := cp.UTC().Add(-s.overlap)
	if s.overlap == 0 {
		// GitHub since is exclusive; explicit zero overlap must still include updates at the checkpoint boundary.
		since = since.Add(-time.Second)
	}
	return since, nil
}

func (s *runState) computeSinceOpt(fam string) (*string, error) {
	if s.prevSnap == nil {
		return nil, nil
	}
	cov, ok := s.prevSnap.Manifest.Coverage[fam]
	if !ok || cov.Checkpoint == nil {
		return nil, nil
	}
	cp, err := time.Parse(time.RFC3339, *cov.Checkpoint)
	if err != nil {
		return nil, err
	}
	since := cp.UTC().Add(-s.overlap)
	if s.overlap == 0 {
		since = since.Add(-time.Second)
	}
	fs := since.Format(time.RFC3339)
	return &fs, nil
}

func (s *runState) refreshParentCommentCount(ctx context.Context, num int64, isIssue bool) (int, error) {
	body, _, err := s.client.getJSON(ctx, "issues", s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues/%d", num)))
	if err != nil {
		return 0, err
	}
	var dto struct {
		ID       FlexibleID `json:"id"`
		Number   int64      `json:"number"`
		Comments *int       `json:"comments"`
	}
	if err := decodeValidatedJSON(body, &dto); err != nil {
		return 0, fmt.Errorf("decode parent: %w", err)
	}
	if dto.Number != num {
		return 0, fmt.Errorf("point response identified issue #%d, expected #%d", dto.Number, num)
	}
	if dto.Comments == nil || *dto.Comments < 0 {
		return 0, fmt.Errorf("point response missing nonnegative comments field")
	}
	expectedID := ""
	if isIssue {
		if iss, ok := s.issues[num]; ok {
			expectedID = iss.ID
		}
	} else if pr, ok := s.pulls[num]; ok {
		expectedID = pr.Provider.IssueID
		if expectedID == "" {
			expectedID = s.prIssueIDs[num]
		}
	}
	if expectedID == "" {
		return 0, fmt.Errorf("expected parent identity unavailable")
	}
	if dto.ID.String() != expectedID {
		return 0, fmt.Errorf("point response id %q does not match expected parent %q", dto.ID, expectedID)
	}
	return *dto.Comments, nil
}

type timelineEventDTO struct {
	Event string      `json:"event"`
	ID    *FlexibleID `json:"id"`
}

func (s *runState) corroborateCommentDeficitViaTimeline(ctx context.Context, num int64, isIssue bool) (int, error) {
	u := s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues/%d/timeline?per_page=%d", num, s.client.perPage))
	res, err := paginateSimple[timelineEventDTO](ctx, s.client, "issue_comments", u, s.repoID, s.canonicalSlug, s.aliases)
	if err != nil {
		return res.Pages, fmt.Errorf("timeline check failed: %w", err)
	}
	if res.LastPageLen >= s.client.perPage {
		return res.Pages, fmt.Errorf("timeline terminal page was full (%d items)", res.LastPageLen)
	}
	parentKind := archive.KindPullRequest
	if isIssue {
		parentKind = archive.KindIssue
	}
	for _, ev := range res.Items {
		if ev.Event != "commented" {
			continue
		}
		if ev.ID == nil {
			return res.Pages, fmt.Errorf("timeline commented event missing id")
		}
		id := ev.ID.String()
		if err := archive.ValidateNativeID(id); err != nil {
			return res.Pages, fmt.Errorf("timeline commented event missing valid id: %w", err)
		}
		c, ok := s.issueComments[id]
		if !ok || c.Parent.Kind != parentKind || c.Parent.Number != num {
			return res.Pages, fmt.Errorf("timeline exposes missing comment id %s for parent #%d", id, num)
		}
		if s.fullMode {
			p, pErr := archive.IssueCommentPath(parentKind, num, id)
			if pErr != nil || !s.seenPaths[p] {
				return res.Pages, fmt.Errorf("timeline exposes unseen comment id %s for parent #%d", id, num)
			}
		}
	}
	return res.Pages, nil
}

func (s *runState) prevLastFull(fam string) *string {
	if s.prevSnap == nil {
		return nil
	}
	cov, ok := s.prevSnap.Manifest.Coverage[fam]
	if !ok || cov.LastFull == nil {
		return nil
	}
	v := *cov.LastFull
	return &v
}

func mergeAliases(existing []string, oldSlug, newSlug string) []string {
	set := make(map[string]bool)
	for _, a := range existing {
		if a != "" && a != newSlug {
			set[a] = true
		}
	}
	if oldSlug != "" && oldSlug != newSlug {
		set[oldSlug] = true
	}
	out := make([]string, 0, len(set))
	for a := range set {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

func cloneExtra(in map[string]json.RawMessage) map[string]json.RawMessage {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out
}

func sortedKeysInt64(m map[int64]bool) []int64 {
	out := make([]int64, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func sortedKeysInt64Pulls(m map[int64]archive.PullRequest) []int64 {
	out := make([]int64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func strPtr(s string) *string { return &s }
func intPtr(n int) *int       { return &n }
func ptrVal(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
