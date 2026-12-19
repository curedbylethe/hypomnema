package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

func (s *runState) reconcileAbsentRecords(ctx context.Context, runStartStr string) error {
	// Labels and milestones are always full-listed when not excluded.
	if !s.excluded["labels"] {
		for _, prev := range s.prevSnap.Labels {
			p := archive.LabelPath(prev.ID)
			if s.seenPaths[p] {
				continue
			}
			s.reconciliation.AbsentLabels++
			s.markUnconfirmed(p, runStartStr, s.familyLastSeen("labels"), "absent_in_full_scan", "label omitted from full listing; no by-ID lookup endpoint")
		}
	}
	if !s.excluded["milestones"] {
		for _, prev := range s.prevSnap.Milestones {
			p := archive.MilestonePath(prev.ID)
			if s.seenPaths[p] {
				continue
			}
			if err := s.probeMilestone(ctx, prev, p, runStartStr); err != nil {
				return err
			}
		}
	}

	if !s.fullMode {
		return nil
	}

	probeTotal := 0
	if !s.excluded["issues"] {
		for _, prev := range s.prevSnap.Issues {
			if !s.seenPaths[archive.IssueRecordPath(prev.Number)] {
				probeTotal++
			}
		}
	}
	if !s.excluded["pulls"] {
		for _, prev := range s.prevSnap.PullRequests {
			if !s.seenPaths[archive.PullRecordPath(prev.Number)] {
				probeTotal++
			}
		}
	}
	if !s.excluded["issue_comments"] {
		for _, prev := range s.prevSnap.IssueComments {
			if p, err := archive.IssueCommentPath(prev.Parent.Kind, prev.Parent.Number, prev.ID); err == nil && !s.seenPaths[p] {
				probeTotal++
			}
		}
	}
	if !s.excluded["reviews"] {
		for _, prev := range s.prevSnap.Reviews {
			if !s.seenPaths[archive.PullReviewPath(prev.Parent.Number, prev.ID)] {
				probeTotal++
			}
		}
	}
	if !s.excluded["review_comments"] {
		for _, prev := range s.prevSnap.ReviewComments {
			if !s.seenPaths[archive.PullReviewCommentPath(prev.Parent.Number, prev.ID)] {
				probeTotal++
			}
		}
	}
	if probeTotal > 0 {
		s.client.emit(ProgressEvent{
			Family:  "reconcile",
			Phase:   "probe",
			Message: fmt.Sprintf("probing %d record(s) absent from full scan", probeTotal),
			Total:   probeTotal,
		})
	}

	if !s.excluded["issues"] {
		for _, prev := range s.prevSnap.Issues {
			p := archive.IssueRecordPath(prev.Number)
			if s.seenPaths[p] {
				continue
			}
			if err := s.probeIssue(ctx, prev, p, runStartStr); err != nil {
				return err
			}
		}
	}
	if !s.excluded["pulls"] {
		for _, prev := range s.prevSnap.PullRequests {
			p := archive.PullRecordPath(prev.Number)
			if s.seenPaths[p] {
				continue
			}
			if err := s.probePull(ctx, prev, p, runStartStr); err != nil {
				return err
			}
		}
	}
	if !s.excluded["issue_comments"] {
		for _, prev := range s.prevSnap.IssueComments {
			p, err := archive.IssueCommentPath(prev.Parent.Kind, prev.Parent.Number, prev.ID)
			if err != nil {
				return err
			}
			if s.seenPaths[p] {
				continue
			}
			if err := s.probeIssueComment(ctx, prev, p, runStartStr); err != nil {
				return err
			}
		}
	}
	if !s.excluded["reviews"] {
		for _, prev := range s.prevSnap.Reviews {
			p := archive.PullReviewPath(prev.Parent.Number, prev.ID)
			if s.seenPaths[p] {
				continue
			}
			if err := s.probeReview(ctx, prev, p, runStartStr); err != nil {
				return err
			}
		}
	}
	if !s.excluded["review_comments"] {
		for _, prev := range s.prevSnap.ReviewComments {
			p := archive.PullReviewCommentPath(prev.Parent.Number, prev.ID)
			if s.seenPaths[p] {
				continue
			}
			if err := s.probeReviewComment(ctx, prev, p, runStartStr); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *runState) probeMilestone(ctx context.Context, prev archive.Milestone, path, runStartStr string) error {
	s.reconciliation.Probed++
	var dto MilestoneDTO
	_, err := s.client.getSingleDTO(ctx, "milestones", s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/milestones/%d", prev.Number)), &dto)
	if err == nil {
		rec, mErr := MapMilestone(dto)
		if mErr != nil {
			return mErr
		}
		rec.Extra = cloneExtra(prev.Extra)
		s.milestones[rec.ID] = rec
		s.seenPaths[path] = true
		s.incRecovered("milestones")
		return nil
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrGone) {
		s.reconciliation.Unavailable404++
		s.markUnconfirmed(path, runStartStr, s.familyLastSeen("milestones"), "probe_unavailable", fmt.Sprintf("milestone #%d probe returned %v", prev.Number, probeStatusLabel(err)))
		return nil
	}
	return err
}

func (s *runState) probeIssue(ctx context.Context, prev archive.Issue, path, runStartStr string) error {
	s.reconciliation.Probed++
	var dto IssueDTO
	_, err := s.client.getSingleDTO(ctx, "issues", s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/issues/%d", prev.Number)), &dto)
	if err == nil {
		if err := s.ingestIssueDTO(dto); err != nil {
			return err
		}
		s.incRecovered("issues")
		return nil
	}
	var redir *RedirectError
	if errors.As(err, &redir) && redir.StatusCode == 301 {
		evidence := s.describeTransferLocation(redir.Location)
		s.reconciliation.Transferred301++
		s.markUnconfirmed(path, runStartStr, s.familyLastSeen("issues"), "transferred", evidence)
		return nil
	}
	if errors.Is(err, ErrGone) {
		apiMsg := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(err.Error(), ErrGone.Error()), ":")))
		isConfirmedDeletion := apiMsg == "deleted" || strings.Contains(apiMsg, "was deleted")
		if s.features.HasIssues && isConfirmedDeletion {
			// Repo read access and enabled Issues were confirmed; record explicit deletion observation while retaining bytes.
			s.reconciliation.Deleted410++
			s.markUnconfirmed(path, runStartStr, s.familyLastSeen("issues"), "provider_deleted_410", "GET issue returned HTTP 410 Gone (issue deleted) with confirmed repository read access")
			return nil
		}
		// Generic 410 or 410 when Issues are disabled must not be mislabeled as deletion (preserves ErrFeatureDisabled).
		s.reconciliation.Unavailable404++
		s.markUnconfirmed(path, runStartStr, s.familyLastSeen("issues"), "probe_unavailable", fmt.Sprintf("GET issue returned non-deletion HTTP 410 (has_issues=%t)", s.features.HasIssues))
		return nil
	}
	if errors.Is(err, ErrNotFound) {
		s.reconciliation.Unavailable404++
		s.markUnconfirmed(path, runStartStr, s.familyLastSeen("issues"), "probe_unavailable", "GET issue returned HTTP 404 Not Found")
		return nil
	}
	return err
}

func (s *runState) probePull(ctx context.Context, prev archive.PullRequest, path, runStartStr string) error {
	s.reconciliation.Probed++
	var dto PullRequestDTO
	_, err := s.client.getSingleDTO(ctx, "pulls", s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/pulls/%d", prev.Number)), &dto)
	if err == nil {
		s.mergeEmbeddedCatalog(dto.Labels, dto.Milestone)
		issueID := prev.Provider.IssueID
		if err := s.ingestPullDTO(dto, issueID); err != nil {
			return err
		}
		s.affectedPRs[prev.Number] = true
		s.incRecovered("pulls")
		// Also probe/collect reviews for recovered PR if reviews are enabled.
		if !s.excluded["reviews"] {
			u := s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/pulls/%d/reviews?per_page=%d", prev.Number, s.client.perPage))
			rRes, rErr := paginateSimple[ReviewDTO](ctx, s.client, "reviews", u, s.repoID, s.canonicalSlug, s.aliases)
			if rErr != nil {
				return rErr
			}
			parent := archive.ParentRef{Kind: archive.KindPullRequest, Number: dto.Number, ID: dto.ID.String()}
			for _, rd := range rRes.Items {
				if rd.State == "PENDING" {
					s.pendingReviewIDs[rd.ID.String()] = true
					continue
				}
				rec, mErr := MapReview(rd, parent)
				if mErr != nil {
					return mErr
				}
				if old, ok := s.reviews[rec.ID]; ok {
					rec.Extra = cloneExtra(old.Extra)
				}
				s.reviews[rec.ID] = rec
				s.seenPaths[archive.PullReviewPath(prev.Number, rec.ID)] = true
			}
		}
		return nil
	}
	var redir *RedirectError
	if errors.As(err, &redir) && redir.StatusCode == 301 {
		s.reconciliation.Transferred301++
		s.markUnconfirmed(path, runStartStr, s.familyLastSeen("pulls"), "transferred", s.describeTransferLocation(redir.Location))
		return nil
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrGone) {
		s.reconciliation.Unavailable404++
		s.markUnconfirmed(path, runStartStr, s.familyLastSeen("pulls"), "probe_unavailable", fmt.Sprintf("GET pull returned %v", probeStatusLabel(err)))
		return nil
	}
	return err
}

func (s *runState) probeIssueComment(ctx context.Context, prev archive.IssueComment, path, runStartStr string) error {
	s.reconciliation.Probed++
	var dto IssueCommentDTO
	_, err := s.client.getSingleDTO(ctx, "issue_comments", s.client.repoURL(s.canonicalSlug, "/issues/comments/"+prev.ID), &dto)
	if err == nil {
		if err := s.ingestIssueCommentDTO(ctx, dto); err != nil {
			return err
		}
		s.incRecovered("issue_comments")
		return nil
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrGone) {
		s.reconciliation.Unavailable404++
		s.markUnconfirmed(path, runStartStr, s.familyLastSeen("issue_comments"), "probe_unavailable", fmt.Sprintf("GET issue_comment returned %v", probeStatusLabel(err)))
		return nil
	}
	return err
}

func (s *runState) probeReview(ctx context.Context, prev archive.Review, path, runStartStr string) error {
	s.reconciliation.Probed++
	var dto ReviewDTO
	_, err := s.client.getSingleDTO(ctx, "reviews", s.client.repoURL(s.canonicalSlug, fmt.Sprintf("/pulls/%d/reviews/%s", prev.Parent.Number, prev.ID)), &dto)
	if err == nil {
		if dto.State == "PENDING" {
			s.unavailableReview(path, runStartStr, "GET review returned non-public PENDING state")
			return nil
		}
		rec, mErr := MapReview(dto, prev.Parent)
		if mErr != nil {
			return mErr
		}
		rec.Extra = cloneExtra(prev.Extra)
		s.reviews[rec.ID] = rec
		s.seenPaths[path] = true
		s.incRecovered("reviews")
		return nil
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrGone) {
		s.unavailableReview(path, runStartStr, fmt.Sprintf("GET review returned %v", probeStatusLabel(err)))
		return nil
	}
	return err
}

func (s *runState) unavailableReview(path, runStartStr, evidence string) {
	s.reconciliation.Unavailable404++
	s.markUnconfirmed(path, runStartStr, s.familyLastSeen("reviews"), "probe_unavailable", evidence)
}

func (s *runState) probeReviewComment(ctx context.Context, prev archive.ReviewComment, path, runStartStr string) error {
	s.reconciliation.Probed++
	var dto ReviewCommentDTO
	_, err := s.client.getSingleDTO(ctx, "review_comments", s.client.repoURL(s.canonicalSlug, "/pulls/comments/"+prev.ID), &dto)
	if err == nil {
		if dto.PullRequestReviewID != nil && s.pendingReviewIDs[dto.PullRequestReviewID.String()] {
			s.reconciliation.Unavailable404++
			s.markUnconfirmed(path, runStartStr, s.familyLastSeen("review_comments"), "probe_unavailable", "review_comment belongs to excluded PENDING review")
			return nil
		}
		if err := s.ingestReviewCommentDTO(ctx, dto); err != nil {
			return err
		}
		s.incRecovered("review_comments")
		return nil
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrGone) {
		s.reconciliation.Unavailable404++
		s.markUnconfirmed(path, runStartStr, s.familyLastSeen("review_comments"), "probe_unavailable", fmt.Sprintf("GET review_comment returned %v", probeStatusLabel(err)))
		return nil
	}
	return err
}

func (s *runState) describeTransferLocation(loc string) string {
	u, err := url.Parse(loc)
	if err != nil || loc == "" {
		return "HTTP 301 transfer redirect with unreadable Location header; destination not imported"
	}
	if !u.IsAbs() {
		u = s.client.baseURL.ResolveReference(u)
	}
	if !s.client.matchesBaseOrigin(u) {
		return fmt.Sprintf("HTTP 301 transfer redirect to external host %s; destination not imported", u.Host)
	}
	return fmt.Sprintf("HTTP 301 transfer redirect to %s; destination not imported", strings.TrimSpace(u.Path))
}

func (s *runState) markUnconfirmed(path, runStartStr, lastSeen, reason, evidence string) {
	if existing, ok := s.unconfirmed[path]; ok {
		// Preserve original Since and LastSeen; upgrade reason/evidence when more specific.
		if reason == "provider_deleted_410" || reason == "transferred" || (existing.Reason == "absent_in_full_scan" && reason == "probe_unavailable") {
			existing.Reason = reason
			existing.Evidence = evidence
			s.unconfirmed[path] = existing
		}
		return
	}
	s.unconfirmed[path] = archive.UnconfirmedRecord{
		Path:     path,
		Since:    runStartStr,
		LastSeen: lastSeen,
		Reason:   reason,
		Evidence: evidence,
	}
}

func (s *runState) clearObservedUnconfirmed() {
	for path := range s.unconfirmed {
		if s.seenPaths[path] {
			delete(s.unconfirmed, path)
			s.reconciliation.ClearedUnconfirmed++
		}
	}
}

func (s *runState) incRecovered(fam string) {
	s.reconciliation.Recovered++
	cov := s.coverage[fam]
	cov.RecoveredGaps++
	s.coverage[fam] = cov
}

func (s *runState) familyLastSeen(fam string) string {
	if s.prevSnap == nil {
		return s.runStart.Format(time.RFC3339)
	}
	if cov, ok := s.prevSnap.Manifest.Coverage[fam]; ok {
		if cov.Checkpoint != nil {
			return *cov.Checkpoint
		}
		if cov.LastFull != nil {
			return *cov.LastFull
		}
	}
	return s.prevSnap.Manifest.Run.Start
}

func (s *runState) checkFeatureDisableLoss() error {
	if s.prevFeatures == nil {
		return nil
	}
	if s.prevFeatures.HasIssues && !s.features.HasIssues && !s.excluded["issues"] {
		unexplained := 0
		for _, prev := range s.prevSnap.Issues {
			p := archive.IssueRecordPath(prev.Number)
			if s.seenPaths[p] {
				continue
			}
			if u, ok := s.unconfirmed[p]; ok && (u.Reason == "provider_deleted_410" || u.Reason == "transferred") {
				continue
			}
			unexplained++
		}
		if unexplained > 0 {
			return fmt.Errorf("%w: has_issues flipped true -> false and %d issue(s) are not confirmable", ErrFeatureDisabled, unexplained)
		}
	}
	if s.prevFeatures.HasPullRequests && !s.features.HasPullRequests && !s.excluded["pulls"] {
		unexplained := 0
		for _, prev := range s.prevSnap.PullRequests {
			p := archive.PullRecordPath(prev.Number)
			if s.seenPaths[p] {
				continue
			}
			if u, ok := s.unconfirmed[p]; ok && u.Reason == "transferred" {
				continue
			}
			unexplained++
		}
		if unexplained > 0 {
			return fmt.Errorf("%w: has_pull_requests flipped true -> false and %d pull request(s) are not confirmable", ErrFeatureDisabled, unexplained)
		}
	}
	return nil
}

func probeStatusLabel(err error) string {
	switch {
	case errors.Is(err, ErrGone):
		return "HTTP 410"
	case errors.Is(err, ErrNotFound):
		return "HTTP 404"
	default:
		return err.Error()
	}
}
