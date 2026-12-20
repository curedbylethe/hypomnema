package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Snapshot holds a complete logical archive state before or after rendering to a Git tree.
type Snapshot struct {
	Manifest       Manifest
	Labels         []Label
	Milestones     []Milestone
	Issues         []Issue
	PullRequests   []PullRequest
	IssueComments  []IssueComment
	Reviews        []Review
	ReviewComments []ReviewComment
	Patches        map[int64][]byte
}

// ValidationDetails reports non-fatal metadata gathered during strict tree parsing.
type ValidationDetails struct {
	HasAdditiveFields bool
	AdditiveFiles     []string
}

var (
	hexColorRe = regexp.MustCompile(`^[0-9a-fA-F]{6}$`)
	sha256Re   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	slugRe     = regexp.MustCompile(`^[^/\s]+/[^/\s]+$`)
)

// Canonicalize sorts all unordered sets deterministically without altering ordered sequences.
func (s *Snapshot) Canonicalize() {
	// In RenderTree/Canonicalize callers construct snapshots programmatically; ensure nil slices become empty arrays only after parseTree checks raw JSON.
	sort.Strings(s.Manifest.Origin.Aliases)
	sort.Strings(s.Manifest.Limitations)
	sort.Slice(s.Manifest.Unconfirmed, func(i, j int) bool {
		return s.Manifest.Unconfirmed[i].Path < s.Manifest.Unconfirmed[j].Path
	})
	for name, cov := range s.Manifest.Coverage {
		if len(cov.ScannedParentNumbers) > 0 {
			nums := append([]int64(nil), cov.ScannedParentNumbers...)
			sort.Slice(nums, func(i, j int) bool { return nums[i] < nums[j] })
			cov.ScannedParentNumbers = nums
			s.Manifest.Coverage[name] = cov
		}
	}

	sort.Slice(s.Labels, func(i, j int) bool { return s.Labels[i].ID < s.Labels[j].ID })
	sort.Slice(s.Milestones, func(i, j int) bool { return s.Milestones[i].ID < s.Milestones[j].ID })
	sort.Slice(s.Issues, func(i, j int) bool { return s.Issues[i].Number < s.Issues[j].Number })
	for i := range s.Issues {
		if s.Issues[i].Assignees == nil {
			s.Issues[i].Assignees = []Actor{}
		}
		if s.Issues[i].LabelIDs == nil {
			s.Issues[i].LabelIDs = []string{}
		}
		sortActors(s.Issues[i].Assignees)
		sort.Strings(s.Issues[i].LabelIDs)
	}
	sort.Slice(s.PullRequests, func(i, j int) bool { return s.PullRequests[i].Number < s.PullRequests[j].Number })
	for i := range s.PullRequests {
		if s.PullRequests[i].Assignees == nil {
			s.PullRequests[i].Assignees = []Actor{}
		}
		if s.PullRequests[i].RequestedReviewers == nil {
			s.PullRequests[i].RequestedReviewers = []Actor{}
		}
		if s.PullRequests[i].RequestedTeams == nil {
			s.PullRequests[i].RequestedTeams = []TeamRef{}
		}
		if s.PullRequests[i].LabelIDs == nil {
			s.PullRequests[i].LabelIDs = []string{}
		}
		sortActors(s.PullRequests[i].Assignees)
		sortActors(s.PullRequests[i].RequestedReviewers)
		sort.Slice(s.PullRequests[i].RequestedTeams, func(a, b int) bool {
			return s.PullRequests[i].RequestedTeams[a].ID < s.PullRequests[i].RequestedTeams[b].ID
		})
		sort.Strings(s.PullRequests[i].LabelIDs)
	}
	sort.Slice(s.IssueComments, func(i, j int) bool { return s.IssueComments[i].ID < s.IssueComments[j].ID })
	sort.Slice(s.Reviews, func(i, j int) bool { return s.Reviews[i].ID < s.Reviews[j].ID })
	sort.Slice(s.ReviewComments, func(i, j int) bool { return s.ReviewComments[i].ID < s.ReviewComments[j].ID })
}

func sortActors(a []Actor) {
	sort.Slice(a, func(i, j int) bool { return a[i].ID < a[j].ID })
}

func parseRFC3339UTC(s, field string) (time.Time, error) {
	if !strings.HasSuffix(s, "Z") {
		return time.Time{}, fmt.Errorf("%w: %s must be RFC3339 UTC ending in 'Z', got %q", ErrValidation, field, s)
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %s invalid RFC3339 timestamp %q: %v", ErrValidation, field, s, err)
	}
	return t.UTC(), nil
}

func checkVersion(v int, ctx string) error {
	if v != FormatVersion {
		return fmt.Errorf("%w: %s has format_version %d, expected %d", ErrUnsupportedVersion, ctx, v, FormatVersion)
	}
	return nil
}

func validateActor(a *Actor, field string) error {
	if a == nil {
		return nil
	}
	if err := ValidateNativeID(a.ID); err != nil {
		return fmt.Errorf("%w: %s.id: %v", ErrValidation, field, err)
	}
	if strings.TrimSpace(a.Login) == "" {
		return fmt.Errorf("%w: %s.login is empty", ErrValidation, field)
	}
	if strings.TrimSpace(a.Type) == "" {
		return fmt.Errorf("%w: %s.type is empty", ErrValidation, field)
	}
	return nil
}

func validateEnum(val, field string, allowed ...string) error {
	for _, a := range allowed {
		if val == a {
			return nil
		}
	}
	return fmt.Errorf("%w: %s has invalid value %q", ErrValidation, field, val)
}

func validateGitRef(ref GitRef, field string) error {
	if strings.TrimSpace(ref.Ref) == "" {
		return fmt.Errorf("%w: %s.ref is empty", ErrValidation, field)
	}
	if strings.TrimSpace(ref.SHA) == "" {
		return fmt.Errorf("%w: %s.sha is empty", ErrValidation, field)
	}
	if ref.Repo != nil {
		if err := ValidateNativeID(ref.Repo.ID); err != nil {
			return fmt.Errorf("%w: %s.repo.id: %v", ErrValidation, field, err)
		}
		if strings.TrimSpace(ref.Repo.FullName) == "" {
			return fmt.Errorf("%w: %s.repo.full_name is empty", ErrValidation, field)
		}
	}
	return nil
}

// Validate enforces all structural, coverage, uniqueness, relational, and artifact invariants.
func (s *Snapshot) Validate() error {
	if err := ValidateManifest(&s.Manifest); err != nil {
		return err
	}

	runStart, _ := parseRFC3339UTC(s.Manifest.Run.Start, "manifest.run.start")
	recordPaths := make(map[string]bool)

	labelIDs := make(map[string]bool, len(s.Labels))
	for _, l := range s.Labels {
		if err := checkVersion(l.FormatVersion, "label "+l.ID); err != nil {
			return err
		}
		if l.Kind != KindLabel {
			return fmt.Errorf("%w: label %q has kind %q", ErrValidation, l.ID, l.Kind)
		}
		if err := ValidateNativeID(l.ID); err != nil {
			return err
		}
		if labelIDs[l.ID] {
			return fmt.Errorf("%w: duplicate label id %q", ErrValidation, l.ID)
		}
		if strings.TrimSpace(l.Name) == "" {
			return fmt.Errorf("%w: label %q has empty name", ErrValidation, l.ID)
		}
		if !hexColorRe.MatchString(l.Color) {
			return fmt.Errorf("%w: label %q has invalid color %q", ErrValidation, l.ID, l.Color)
		}
		labelIDs[l.ID] = true
		recordPaths[LabelPath(l.ID)] = true
	}

	milestoneIDs := make(map[string]bool, len(s.Milestones))
	milestoneNums := make(map[int64]bool, len(s.Milestones))
	for _, m := range s.Milestones {
		if err := checkVersion(m.FormatVersion, "milestone "+m.ID); err != nil {
			return err
		}
		if m.Kind != KindMilestone {
			return fmt.Errorf("%w: milestone %q has kind %q", ErrValidation, m.ID, m.Kind)
		}
		if err := ValidateNativeID(m.ID); err != nil {
			return err
		}
		if err := ValidateNumber(m.Number); err != nil {
			return err
		}
		if milestoneIDs[m.ID] {
			return fmt.Errorf("%w: duplicate milestone id %q", ErrValidation, m.ID)
		}
		if milestoneNums[m.Number] {
			return fmt.Errorf("%w: duplicate milestone number %d", ErrValidation, m.Number)
		}
		if strings.TrimSpace(m.Title) == "" {
			return fmt.Errorf("%w: milestone %q has empty title", ErrValidation, m.ID)
		}
		if err := validateEnum(m.State, "milestone.state", "open", "closed"); err != nil {
			return err
		}
		if err := validateActor(m.Author, "milestone.author"); err != nil {
			return err
		}
		if _, err := parseRFC3339UTC(m.CreatedAt, "milestone.created_at"); err != nil {
			return err
		}
		if _, err := parseRFC3339UTC(m.UpdatedAt, "milestone.updated_at"); err != nil {
			return err
		}
		if m.DueOn != nil {
			if _, err := parseRFC3339UTC(*m.DueOn, "milestone.due_on"); err != nil {
				return err
			}
		}
		if m.ClosedAt != nil {
			if _, err := parseRFC3339UTC(*m.ClosedAt, "milestone.closed_at"); err != nil {
				return err
			}
		}
		milestoneIDs[m.ID] = true
		milestoneNums[m.Number] = true
		recordPaths[MilestonePath(m.ID)] = true
	}

	sharedNumbers := make(map[int64]string, len(s.Issues)+len(s.PullRequests))
	allIssueIDs := make(map[string]int64, len(s.Issues)+len(s.PullRequests))
	issueIDs := make(map[string]bool, len(s.Issues))
	issuesByNumber := make(map[int64]Issue, len(s.Issues))

	for _, iss := range s.Issues {
		if err := checkVersion(iss.FormatVersion, fmt.Sprintf("issue #%d", iss.Number)); err != nil {
			return err
		}
		if iss.Kind != KindIssue {
			return fmt.Errorf("%w: issue #%d has kind %q", ErrValidation, iss.Number, iss.Kind)
		}
		if err := ValidateNativeID(iss.ID); err != nil {
			return err
		}
		if err := ValidateNumber(iss.Number); err != nil {
			return err
		}
		if issueIDs[iss.ID] || allIssueIDs[iss.ID] != 0 {
			return fmt.Errorf("%w: duplicate issue id %q", ErrValidation, iss.ID)
		}
		if prev, exists := sharedNumbers[iss.Number]; exists {
			return fmt.Errorf("%w: number %d collides with existing %s", ErrValidation, iss.Number, prev)
		}
		if strings.TrimSpace(iss.URL) == "" || strings.TrimSpace(iss.Title) == "" {
			return fmt.Errorf("%w: issue #%d missing url or title", ErrValidation, iss.Number)
		}
		if err := validateEnum(iss.State, "issue.state", "open", "closed"); err != nil {
			return err
		}
		if err := validateActor(iss.Author, "issue.author"); err != nil {
			return err
		}
		for i := range iss.Assignees {
			if err := validateActor(&iss.Assignees[i], "issue.assignee"); err != nil {
				return err
			}
		}
		for _, lid := range iss.LabelIDs {
			if !labelIDs[lid] {
				return fmt.Errorf("%w: issue #%d references missing label_id %q", ErrValidation, iss.Number, lid)
			}
		}
		if iss.MilestoneID != nil && !milestoneIDs[*iss.MilestoneID] {
			return fmt.Errorf("%w: issue #%d references missing milestone_id %q", ErrValidation, iss.Number, *iss.MilestoneID)
		}
		if _, err := parseRFC3339UTC(iss.CreatedAt, "issue.created_at"); err != nil {
			return err
		}
		if _, err := parseRFC3339UTC(iss.UpdatedAt, "issue.updated_at"); err != nil {
			return err
		}
		if iss.ClosedAt != nil {
			if _, err := parseRFC3339UTC(*iss.ClosedAt, "issue.closed_at"); err != nil {
				return err
			}
		}
		issueIDs[iss.ID] = true
		allIssueIDs[iss.ID] = iss.Number
		sharedNumbers[iss.Number] = KindIssue
		issuesByNumber[iss.Number] = iss
		recordPaths[IssueRecordPath(iss.Number)] = true
	}

	prIDs := make(map[string]bool, len(s.PullRequests))
	prsByNumber := make(map[int64]PullRequest, len(s.PullRequests))
	patchDeclared := 0

	for _, pr := range s.PullRequests {
		if err := checkVersion(pr.FormatVersion, fmt.Sprintf("pull_request #%d", pr.Number)); err != nil {
			return err
		}
		if pr.Kind != KindPullRequest {
			return fmt.Errorf("%w: pull_request #%d has kind %q", ErrValidation, pr.Number, pr.Kind)
		}
		if err := ValidateNativeID(pr.ID); err != nil {
			return err
		}
		if err := ValidateNumber(pr.Number); err != nil {
			return err
		}
		if prIDs[pr.ID] {
			return fmt.Errorf("%w: duplicate pull_request id %q", ErrValidation, pr.ID)
		}
		if err := ValidateNativeID(pr.Provider.IssueID); err != nil {
			return fmt.Errorf("%w: pull_request #%d provider.issue_id: %v", ErrValidation, pr.Number, err)
		}
		if prevNum := allIssueIDs[pr.Provider.IssueID]; prevNum != 0 {
			return fmt.Errorf("%w: pull_request #%d provider.issue_id %q collides with item #%d", ErrValidation, pr.Number, pr.Provider.IssueID, prevNum)
		}
		if prev, exists := sharedNumbers[pr.Number]; exists {
			return fmt.Errorf("%w: number %d collides with existing %s", ErrValidation, pr.Number, prev)
		}
		if strings.TrimSpace(pr.URL) == "" || strings.TrimSpace(pr.Title) == "" {
			return fmt.Errorf("%w: pull_request #%d missing url or title", ErrValidation, pr.Number)
		}
		if err := validateEnum(pr.State, "pull_request.state", "open", "closed"); err != nil {
			return err
		}
		if err := validateActor(pr.Author, "pull_request.author"); err != nil {
			return err
		}
		for i := range pr.Assignees {
			if err := validateActor(&pr.Assignees[i], "pull_request.assignee"); err != nil {
				return err
			}
		}
		for i := range pr.RequestedReviewers {
			if err := validateActor(&pr.RequestedReviewers[i], "pull_request.requested_reviewer"); err != nil {
				return err
			}
		}
		for _, team := range pr.RequestedTeams {
			if err := ValidateNativeID(team.ID); err != nil {
				return fmt.Errorf("%w: pull_request #%d requested_team.id: %v", ErrValidation, pr.Number, err)
			}
			if strings.TrimSpace(team.Slug) == "" || strings.TrimSpace(team.Name) == "" {
				return fmt.Errorf("%w: pull_request #%d requested_team missing slug or name", ErrValidation, pr.Number)
			}
		}
		for _, lid := range pr.LabelIDs {
			if !labelIDs[lid] {
				return fmt.Errorf("%w: pull_request #%d references missing label_id %q", ErrValidation, pr.Number, lid)
			}
		}
		if pr.MilestoneID != nil && !milestoneIDs[*pr.MilestoneID] {
			return fmt.Errorf("%w: pull_request #%d references missing milestone_id %q", ErrValidation, pr.Number, *pr.MilestoneID)
		}
		if err := validateGitRef(pr.Base, fmt.Sprintf("pull_request #%d base", pr.Number)); err != nil {
			return err
		}
		if err := validateGitRef(pr.Head, fmt.Sprintf("pull_request #%d head", pr.Number)); err != nil {
			return err
		}
		if _, err := parseRFC3339UTC(pr.CreatedAt, "pull_request.created_at"); err != nil {
			return err
		}
		if _, err := parseRFC3339UTC(pr.UpdatedAt, "pull_request.updated_at"); err != nil {
			return err
		}
		if pr.ClosedAt != nil {
			if _, err := parseRFC3339UTC(*pr.ClosedAt, "pull_request.closed_at"); err != nil {
				return err
			}
		}
		if pr.MergedAt != nil {
			if _, err := parseRFC3339UTC(*pr.MergedAt, "pull_request.merged_at"); err != nil {
				return err
			}
		}
		if pr.Provider.Patch != nil {
			patchDeclared++
			if err := validatePatch(pr.Number, pr.Provider.Patch, s.Patches[pr.Number]); err != nil {
				return err
			}
		} else if _, exists := s.Patches[pr.Number]; exists {
			return fmt.Errorf("%w: patch bytes supplied for PR #%d without provider.patch metadata", ErrValidation, pr.Number)
		}
		prIDs[pr.ID] = true
		allIssueIDs[pr.Provider.IssueID] = pr.Number
		sharedNumbers[pr.Number] = KindPullRequest
		prsByNumber[pr.Number] = pr
		recordPaths[PullRecordPath(pr.Number)] = true
	}

	for num := range s.Patches {
		if _, ok := prsByNumber[num]; !ok {
			return fmt.Errorf("%w: orphan patch bytes for unknown PR #%d", ErrValidation, num)
		}
	}
	if patchDeclared != len(s.Patches) {
		return fmt.Errorf("%w: declared patch count %d != stored patch count %d", ErrValidation, patchDeclared, len(s.Patches))
	}

	commentIDs := make(map[string]bool, len(s.IssueComments))
	for _, c := range s.IssueComments {
		if err := checkVersion(c.FormatVersion, "issue_comment "+c.ID); err != nil {
			return err
		}
		if c.Kind != KindIssueComment {
			return fmt.Errorf("%w: issue_comment %q has kind %q", ErrValidation, c.ID, c.Kind)
		}
		if err := ValidateNativeID(c.ID); err != nil {
			return err
		}
		if commentIDs[c.ID] {
			return fmt.Errorf("%w: duplicate issue_comment id %q", ErrValidation, c.ID)
		}
		if strings.TrimSpace(c.URL) == "" {
			return fmt.Errorf("%w: issue_comment %q missing url", ErrValidation, c.ID)
		}
		if err := validateParent(c.Parent, issuesByNumber, prsByNumber, true); err != nil {
			return fmt.Errorf("issue_comment %q: %w", c.ID, err)
		}
		if err := validateActor(c.Author, "issue_comment.author"); err != nil {
			return err
		}
		if _, err := parseRFC3339UTC(c.CreatedAt, "issue_comment.created_at"); err != nil {
			return err
		}
		if _, err := parseRFC3339UTC(c.UpdatedAt, "issue_comment.updated_at"); err != nil {
			return err
		}
		p, err := IssueCommentPath(c.Parent.Kind, c.Parent.Number, c.ID)
		if err != nil {
			return err
		}
		commentIDs[c.ID] = true
		recordPaths[p] = true
	}

	reviewPRByID := make(map[string]int64, len(s.Reviews))
	for _, r := range s.Reviews {
		if err := checkVersion(r.FormatVersion, "review "+r.ID); err != nil {
			return err
		}
		if r.Kind != KindReview {
			return fmt.Errorf("%w: review %q has kind %q", ErrValidation, r.ID, r.Kind)
		}
		if err := ValidateNativeID(r.ID); err != nil {
			return err
		}
		if reviewPRByID[r.ID] != 0 {
			return fmt.Errorf("%w: duplicate review id %q", ErrValidation, r.ID)
		}
		if strings.TrimSpace(r.URL) == "" {
			return fmt.Errorf("%w: review %q missing url", ErrValidation, r.ID)
		}
		if err := validateParent(r.Parent, issuesByNumber, prsByNumber, false); err != nil {
			return fmt.Errorf("review %q: %w", r.ID, err)
		}
		if err := validateActor(r.Author, "review.author"); err != nil {
			return err
		}
		// Private pending reviews must never be persisted.
		if err := validateEnum(r.State, "review.state", "APPROVED", "CHANGES_REQUESTED", "COMMENTED", "DISMISSED"); err != nil {
			return err
		}
		if r.SubmittedAt != nil {
			if _, err := parseRFC3339UTC(*r.SubmittedAt, "review.submitted_at"); err != nil {
				return err
			}
		}
		reviewPRByID[r.ID] = r.Parent.Number
		recordPaths[PullReviewPath(r.Parent.Number, r.ID)] = true
	}

	rcPRByID := make(map[string]int64, len(s.ReviewComments))
	rcReplyTo := make(map[string]string, len(s.ReviewComments))
	for _, rc := range s.ReviewComments {
		if err := checkVersion(rc.FormatVersion, "review_comment "+rc.ID); err != nil {
			return err
		}
		if rc.Kind != KindReviewComment {
			return fmt.Errorf("%w: review_comment %q has kind %q", ErrValidation, rc.ID, rc.Kind)
		}
		if err := ValidateNativeID(rc.ID); err != nil {
			return err
		}
		if rcPRByID[rc.ID] != 0 {
			return fmt.Errorf("%w: duplicate review_comment id %q", ErrValidation, rc.ID)
		}
		if strings.TrimSpace(rc.URL) == "" || strings.TrimSpace(rc.Path) == "" {
			return fmt.Errorf("%w: review_comment %q missing url or path", ErrValidation, rc.ID)
		}
		if err := validateParent(rc.Parent, issuesByNumber, prsByNumber, false); err != nil {
			return fmt.Errorf("review_comment %q: %w", rc.ID, err)
		}
		if rc.ReviewID != nil {
			if revPR := reviewPRByID[*rc.ReviewID]; revPR == 0 || revPR != rc.Parent.Number {
				return fmt.Errorf("%w: review_comment %q references invalid review_id %q for PR #%d", ErrValidation, rc.ID, *rc.ReviewID, rc.Parent.Number)
			}
		}
		if err := validateActor(rc.Author, "review_comment.author"); err != nil {
			return err
		}
		if _, err := parseRFC3339UTC(rc.CreatedAt, "review_comment.created_at"); err != nil {
			return err
		}
		if _, err := parseRFC3339UTC(rc.UpdatedAt, "review_comment.updated_at"); err != nil {
			return err
		}
		rcPRByID[rc.ID] = rc.Parent.Number
		if rc.InReplyToID != nil {
			rcReplyTo[rc.ID] = *rc.InReplyToID
		}
		recordPaths[PullReviewCommentPath(rc.Parent.Number, rc.ID)] = true
	}

	// Validate inline reply targets exist on the same PR and form an acyclic chain.
	for id, target := range rcReplyTo {
		if id == target {
			return fmt.Errorf("%w: review_comment %q replies to itself", ErrValidation, id)
		}
		targetPR := rcPRByID[target]
		if targetPR == 0 || targetPR != rcPRByID[id] {
			return fmt.Errorf("%w: review_comment %q in_reply_to_id %q does not exist on PR #%d", ErrValidation, id, target, rcPRByID[id])
		}
	}
	for id := range rcReplyTo {
		visited := map[string]bool{id: true}
		cur := rcReplyTo[id]
		for cur != "" {
			if visited[cur] {
				return fmt.Errorf("%w: review_comment reply cycle detected at %q", ErrValidation, cur)
			}
			visited[cur] = true
			cur = rcReplyTo[cur]
		}
	}

	// Validate unconfirmed record references.
	seenUnconfirmed := make(map[string]bool, len(s.Manifest.Unconfirmed))
	for _, u := range s.Manifest.Unconfirmed {
		if !recordPaths[u.Path] {
			return fmt.Errorf("%w: unconfirmed path %q does not resolve to a record in snapshot", ErrValidation, u.Path)
		}
		if seenUnconfirmed[u.Path] {
			return fmt.Errorf("%w: duplicate unconfirmed entry for %q", ErrValidation, u.Path)
		}
		if _, err := parseRFC3339UTC(u.Since, "unconfirmed.since"); err != nil {
			return err
		}
		if _, err := parseRFC3339UTC(u.LastSeen, "unconfirmed.last_seen"); err != nil {
			return err
		}
		if err := validateEnum(u.Reason, "unconfirmed.reason",
			"absent_in_full_scan", "probe_unavailable", "provider_deleted_410", "transferred"); err != nil {
			return err
		}
		if strings.TrimSpace(u.Evidence) == "" {
			return fmt.Errorf("%w: unconfirmed %q has empty evidence", ErrValidation, u.Path)
		}
		seenUnconfirmed[u.Path] = true
	}

	// Verify exact stored counts and checkpoint semantics per coverage family.
	actualCounts := map[string]int{
		"issues":          len(s.Issues),
		"pulls":           len(s.PullRequests),
		"issue_comments":  len(s.IssueComments),
		"reviews":         len(s.Reviews),
		"review_comments": len(s.ReviewComments),
		"labels":          len(s.Labels),
		"milestones":      len(s.Milestones),
		"patches":         len(s.Patches),
	}
	for _, fam := range RequiredCoverageFamilies {
		cov, ok := s.Manifest.Coverage[fam]
		if !ok {
			return fmt.Errorf("%w: manifest.coverage missing required family %q", ErrValidation, fam)
		}
		if err := validateCoverageFamily(fam, cov, s.Manifest.Run.Mode, runStart, actualCounts[fam]); err != nil {
			return err
		}
	}
	for fam, cov := range s.Manifest.Coverage {
		if _, isReq := actualCounts[fam]; isReq {
			continue
		}
		if err := validateCoverageFamily(fam, cov, s.Manifest.Run.Mode, runStart, cov.Stored); err != nil {
			return err
		}
	}

	return nil
}

// ValidateManifest checks manifest metadata independently of the records.
func ValidateManifest(m *Manifest) error {
	if err := checkVersion(m.FormatVersion, "manifest"); err != nil {
		return err
	}
	if strings.TrimSpace(m.Producer.Name) == "" || strings.TrimSpace(m.Producer.Version) == "" {
		return fmt.Errorf("%w: manifest.producer name and version are required", ErrValidation)
	}
	if strings.TrimSpace(m.Origin.Provider) == "" {
		return fmt.Errorf("%w: manifest.origin.provider is required", ErrValidation)
	}
	if m.Origin.Instance == "" || strings.ToLower(m.Origin.Instance) != m.Origin.Instance {
		return fmt.Errorf("%w: manifest.origin.instance must be non-empty lowercase, got %q", ErrValidation, m.Origin.Instance)
	}
	if err := ValidateNativeID(m.Origin.RepositoryID); err != nil {
		return fmt.Errorf("%w: manifest.origin.repository_id: %v", ErrValidation, err)
	}
	if err := ValidateNativeID(m.Origin.OwnerID); err != nil {
		return fmt.Errorf("%w: manifest.origin.owner_id: %v", ErrValidation, err)
	}
	if !slugRe.MatchString(m.Origin.Slug) {
		return fmt.Errorf("%w: manifest.origin.slug %q must match owner/repo", ErrValidation, m.Origin.Slug)
	}
	for _, alias := range m.Origin.Aliases {
		if !slugRe.MatchString(alias) {
			return fmt.Errorf("%w: manifest.origin.alias %q must match owner/repo", ErrValidation, alias)
		}
	}
	if err := validateEnum(m.Origin.Visibility, "manifest.origin.visibility", "public", "private", "internal", "unknown"); err != nil {
		return err
	}
	if strings.TrimSpace(m.APIVersion) == "" {
		return fmt.Errorf("%w: manifest.api_version is required", ErrValidation)
	}
	if err := validateEnum(m.Access.Class, "manifest.access.class", "anonymous", "authenticated", "fixture"); err != nil {
		return err
	}
	if err := validateEnum(m.Run.Mode, "manifest.run.mode", "full", "incremental"); err != nil {
		return err
	}
	start, err := parseRFC3339UTC(m.Run.Start, "manifest.run.start")
	if err != nil {
		return err
	}
	end, err := parseRFC3339UTC(m.Run.End, "manifest.run.end")
	if err != nil {
		return err
	}
	if end.Before(start) {
		return fmt.Errorf("%w: manifest.run.end %s precedes run.start %s", ErrValidation, m.Run.End, m.Run.Start)
	}
	if m.Run.OverlapSeconds < 0 {
		return fmt.Errorf("%w: manifest.run.overlap_seconds must be >= 0", ErrValidation)
	}
	if m.Markdown.Mode != MarkdownModeCompleteTranscript {
		return fmt.Errorf("%w: manifest.markdown.mode must be %q, got %q", ErrValidation, MarkdownModeCompleteTranscript, m.Markdown.Mode)
	}
	if m.Coverage == nil {
		return fmt.Errorf("%w: manifest.coverage is required", ErrValidation)
	}
	for k := range m.Extra {
		if strings.EqualFold(k, "complete") {
			return fmt.Errorf("%w: manifest must not contain global 'complete' field", ErrValidation)
		}
	}
	if m.Unconfirmed == nil {
		return fmt.Errorf("%w: manifest.unconfirmed must be an array", ErrValidation)
	}
	if m.Limitations == nil {
		return fmt.Errorf("%w: manifest.limitations must be an array", ErrValidation)
	}
	for _, lim := range m.Limitations {
		if strings.TrimSpace(lim) == "" {
			return fmt.Errorf("%w: manifest.limitations contains empty entry", ErrValidation)
		}
	}
	return nil
}

func validateCoverageFamily(fam string, cov FamilyCoverage, runMode string, runStart time.Time, actualCount int) error {
	if err := validateEnum(cov.Mode, "coverage."+fam+".mode", "full", "since", "affected_parents", "excluded"); err != nil {
		return err
	}
	if cov.Stored < 0 {
		return fmt.Errorf("%w: coverage.%s.stored must be >= 0, got %d", ErrValidation, fam, cov.Stored)
	}
	if cov.Stored != actualCount {
		return fmt.Errorf("%w: coverage.%s.stored is %d, actual record count is %d", ErrValidation, fam, cov.Stored, actualCount)
	}
	if cov.RecoveredGaps < 0 {
		return fmt.Errorf("%w: coverage.%s.recovered_gaps must be >= 0", ErrValidation, fam)
	}
	for name, p := range map[string]*int{
		"pages":           cov.Pages,
		"seen":            cov.Seen,
		"parents_scanned": cov.ParentsScanned,
		"known_parents":   cov.KnownParents,
	} {
		if p != nil && *p < 0 {
			return fmt.Errorf("%w: coverage.%s.%s must be >= 0, got %d", ErrValidation, fam, name, *p)
		}
	}
	for _, num := range cov.ScannedParentNumbers {
		if num < 1 {
			return fmt.Errorf("%w: coverage.%s.scanned_parent_numbers contains invalid number %d", ErrValidation, fam, num)
		}
	}
	if cov.Mode == "excluded" {
		if cov.Checkpoint != nil {
			return fmt.Errorf("%w: excluded family %q must have null checkpoint", ErrValidation, fam)
		}
		if cov.ExclusionReason == nil || strings.TrimSpace(*cov.ExclusionReason) == "" {
			return fmt.Errorf("%w: excluded family %q requires exclusion_reason", ErrValidation, fam)
		}
		return nil
	}
	if cov.From != nil {
		if _, err := parseRFC3339UTC(*cov.From, "coverage."+fam+".from"); err != nil {
			return err
		}
	}
	if cov.Checkpoint != nil {
		cp, err := parseRFC3339UTC(*cov.Checkpoint, "coverage."+fam+".checkpoint")
		if err != nil {
			return err
		}
		if cp.After(runStart) {
			return fmt.Errorf("%w: coverage.%s.checkpoint %s exceeds run.start %s", ErrValidation, fam, *cov.Checkpoint, runStart.Format(time.RFC3339))
		}
	}
	if cov.LastFull != nil {
		if _, err := parseRFC3339UTC(*cov.LastFull, "coverage."+fam+".last_full"); err != nil {
			return err
		}
	}
	if cov.Mode == "since" && (cov.From == nil || cov.Checkpoint == nil) {
		return fmt.Errorf("%w: coverage.%s mode 'since' requires from and checkpoint", ErrValidation, fam)
	}
	if runMode == "full" && (cov.Mode != "full" || cov.LastFull == nil) {
		return fmt.Errorf("%w: full run requires non-excluded family %q to have mode 'full' and last_full timestamp", ErrValidation, fam)
	}
	return nil
}

func validateParent(p ParentRef, issues map[int64]Issue, prs map[int64]PullRequest, allowIssue bool) error {
	if err := ValidateNumber(p.Number); err != nil {
		return err
	}
	if err := ValidateNativeID(p.ID); err != nil {
		return err
	}
	switch p.Kind {
	case KindIssue:
		if !allowIssue {
			return fmt.Errorf("%w: parent kind must be pull_request, got issue", ErrValidation)
		}
		iss, ok := issues[p.Number]
		if !ok || iss.ID != p.ID {
			return fmt.Errorf("%w: parent issue #%d (id %q) not found", ErrValidation, p.Number, p.ID)
		}
	case KindPullRequest:
		pr, ok := prs[p.Number]
		if !ok || pr.ID != p.ID {
			return fmt.Errorf("%w: parent pull_request #%d (id %q) not found", ErrValidation, p.Number, p.ID)
		}
	default:
		return fmt.Errorf("%w: invalid parent kind %q", ErrValidation, p.Kind)
	}
	return nil
}

func validatePatch(prNum int64, meta *PatchArtifact, data []byte) error {
	expectedPath := PullPatchPath(prNum)
	if meta.Path != expectedPath {
		return fmt.Errorf("%w: PR #%d patch path %q must be %q", ErrValidation, prNum, meta.Path, expectedPath)
	}
	if strings.TrimSpace(meta.MediaType) == "" || strings.TrimSpace(meta.BaseSHA) == "" || strings.TrimSpace(meta.HeadSHA) == "" {
		return fmt.Errorf("%w: PR #%d patch missing media_type, base_sha, or head_sha", ErrValidation, prNum)
	}
	if _, err := parseRFC3339UTC(meta.ObservedAt, "patch.observed_at"); err != nil {
		return err
	}
	if !sha256Re.MatchString(meta.SHA256) {
		return fmt.Errorf("%w: PR #%d patch has invalid sha256 %q", ErrValidation, prNum, meta.SHA256)
	}
	if err := validateEnum(meta.State, "patch.state", "current", "stale", "empty_confirmed"); err != nil {
		return err
	}
	if int64(len(data)) != meta.ByteLength {
		return fmt.Errorf("%w: PR #%d patch byte_length %d != actual %d", ErrValidation, prNum, meta.ByteLength, len(data))
	}
	sum := sha256.Sum256(data)
	actualHex := hex.EncodeToString(sum[:])
	if actualHex != meta.SHA256 {
		return fmt.Errorf("%w: PR #%d patch sha256 %s != actual %s", ErrValidation, prNum, meta.SHA256, actualHex)
	}
	return nil
}
