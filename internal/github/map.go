package github

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// NormalizeTimestamp parses an RFC3339/RFC3339Nano timestamp and formats it as UTC RFC3339.
func NormalizeTimestamp(raw, field string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("%s is empty", field)
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return "", fmt.Errorf("invalid timestamp for %s (%q): %w", field, raw, err)
	}
	return t.UTC().Format(time.RFC3339), nil
}

// NormalizeNullableTimestamp normalizes an optional RFC3339 timestamp pointer.
func NormalizeNullableTimestamp(raw *string, field string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	s, err := NormalizeTimestamp(*raw, field)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func parsePositiveDecimalStrict(s string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("empty number")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("non-digit in number %q", s)
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != s {
		return 0, fmt.Errorf("invalid positive number %q", s)
	}
	return n, nil
}

// ParseParentURL validates that rawURL belongs to the expected repository and extracts the parent number.
// resource must be "issues" or "pulls".
func ParseParentURL(rawURL, baseURL, repoID, canonicalSlug string, aliases []string, resource string) (int64, error) {
	if err := ValidateScopedURL(rawURL, baseURL, repoID, canonicalSlug, aliases); err != nil {
		return 0, fmt.Errorf("parent url rejected: %w", err)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return 0, fmt.Errorf("parse parent url %q: %w", rawURL, err)
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	var resIdx int
	switch {
	case len(parts) == 4 && parts[0] == "repositories":
		resIdx = 2
	case len(parts) == 5 && parts[0] == "repos":
		resIdx = 3
	default:
		return 0, fmt.Errorf("unexpected parent url path %q", u.Path)
	}
	if parts[resIdx] != resource {
		return 0, fmt.Errorf("expected resource %q in parent url %q, got %q", resource, u.Path, parts[resIdx])
	}
	return parsePositiveDecimalStrict(parts[resIdx+1])
}

func mapActor(a *ActorDTO) *archive.Actor {
	if a == nil {
		return nil
	}
	return &archive.Actor{
		ID:     a.ID.String(),
		Login:  a.Login,
		Type:   a.Type,
		NodeID: a.NodeID,
	}
}

func mapActors(in []ActorDTO) []archive.Actor {
	if len(in) == 0 {
		return []archive.Actor{}
	}
	out := make([]archive.Actor, 0, len(in))
	for i := range in {
		out = append(out, *mapActor(&in[i]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func mapTeams(in []TeamDTO) []archive.TeamRef {
	if len(in) == 0 {
		return []archive.TeamRef{}
	}
	out := make([]archive.TeamRef, 0, len(in))
	for _, t := range in {
		out = append(out, archive.TeamRef{
			ID:   t.ID.String(),
			Slug: t.Slug,
			Name: t.Name,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func mapLabelIDs(labels []LabelDTO) []string {
	if len(labels) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(labels))
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		id := l.ID.String()
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func mapGitRef(g GitRefDTO) archive.GitRef {
	var repo *archive.RepoRef
	if g.Repo != nil {
		repo = &archive.RepoRef{
			ID:       g.Repo.ID.String(),
			FullName: g.Repo.FullName,
			Private:  g.Repo.Private,
		}
	}
	return archive.GitRef{
		Ref:   g.Ref,
		SHA:   g.SHA,
		Label: g.Label,
		Repo:  repo,
	}
}

// MapVisibility normalizes GitHub repository visibility fields to the v1 manifest enum.
func MapVisibility(repo RepoDTO) string {
	switch strings.ToLower(strings.TrimSpace(repo.Visibility)) {
	case "public", "private", "internal":
		return strings.ToLower(strings.TrimSpace(repo.Visibility))
	}
	if repo.Private {
		return "private"
	}
	return "public"
}

// MapFeatureFlags extracts repository feature availability flags.
func MapFeatureFlags(repo RepoDTO) archive.FeatureFlags {
	hasPRs := true
	if repo.HasPullRequests != nil {
		hasPRs = *repo.HasPullRequests
	}
	return archive.FeatureFlags{
		HasIssues:       repo.HasIssues,
		HasPullRequests: hasPRs,
	}
}

// MapLabel converts a GitHub LabelDTO to a canonical v1 Label record.
func MapLabel(dto LabelDTO) archive.Label {
	var archived *bool
	if dto.Archived != nil {
		v := *dto.Archived
		archived = &v
	} else if dto.ArchivedAt != nil && strings.TrimSpace(*dto.ArchivedAt) != "" {
		v := true
		archived = &v
	}
	return archive.Label{
		FormatVersion: archive.FormatVersion,
		Kind:          archive.KindLabel,
		ID:            dto.ID.String(),
		NodeID:        dto.NodeID,
		URL:           dto.URL,
		Name:          dto.Name,
		Description:   copyStringPtr(dto.Description),
		Color:         dto.Color,
		Default:       dto.Default,
		Archived:      archived,
	}
}

// MapMilestone converts a GitHub MilestoneDTO to a canonical v1 Milestone record.
func MapMilestone(dto MilestoneDTO) (archive.Milestone, error) {
	created, err := NormalizeTimestamp(dto.CreatedAt, fmt.Sprintf("milestone %d created_at", dto.Number))
	if err != nil {
		return archive.Milestone{}, err
	}
	updated, err := NormalizeTimestamp(dto.UpdatedAt, fmt.Sprintf("milestone %d updated_at", dto.Number))
	if err != nil {
		return archive.Milestone{}, err
	}
	dueOn, err := NormalizeNullableTimestamp(dto.DueOn, fmt.Sprintf("milestone %d due_on", dto.Number))
	if err != nil {
		return archive.Milestone{}, err
	}
	closedAt, err := NormalizeNullableTimestamp(dto.ClosedAt, fmt.Sprintf("milestone %d closed_at", dto.Number))
	if err != nil {
		return archive.Milestone{}, err
	}
	return archive.Milestone{
		FormatVersion: archive.FormatVersion,
		Kind:          archive.KindMilestone,
		ID:            dto.ID.String(),
		NodeID:        dto.NodeID,
		URL:           firstNonEmpty(dto.URL, dto.HTMLURL),
		Number:        dto.Number,
		Title:         dto.Title,
		Description:   copyStringPtr(dto.Description),
		State:         dto.State,
		Author:        mapActor(dto.Creator),
		CreatedAt:     created,
		UpdatedAt:     updated,
		DueOn:         dueOn,
		ClosedAt:      closedAt,
	}, nil
}

// MapIssue converts a GitHub IssueDTO (without pull_request marker) to a canonical v1 Issue.
func MapIssue(dto IssueDTO) (archive.Issue, error) {
	created, err := NormalizeTimestamp(dto.CreatedAt, fmt.Sprintf("issue #%d created_at", dto.Number))
	if err != nil {
		return archive.Issue{}, err
	}
	updated, err := NormalizeTimestamp(dto.UpdatedAt, fmt.Sprintf("issue #%d updated_at", dto.Number))
	if err != nil {
		return archive.Issue{}, err
	}
	closedAt, err := NormalizeNullableTimestamp(dto.ClosedAt, fmt.Sprintf("issue #%d closed_at", dto.Number))
	if err != nil {
		return archive.Issue{}, err
	}
	var milestoneID *string
	if dto.Milestone != nil {
		id := dto.Milestone.ID.String()
		milestoneID = &id
	}
	var prov *archive.IssueProvider
	if dto.AuthorAssociation != "" {
		prov = &archive.IssueProvider{AuthorAssociation: dto.AuthorAssociation}
	}
	return archive.Issue{
		FormatVersion:    archive.FormatVersion,
		Kind:             archive.KindIssue,
		ID:               dto.ID.String(),
		NodeID:           dto.NodeID,
		Number:           dto.Number,
		URL:              firstNonEmpty(dto.HTMLURL, dto.URL),
		Title:            dto.Title,
		Body:             copyStringPtr(dto.Body),
		State:            dto.State,
		StateReason:      copyStringPtr(dto.StateReason),
		Author:           mapActor(dto.User),
		Assignees:        mapActors(dto.Assignees),
		LabelIDs:         mapLabelIDs(dto.Labels),
		MilestoneID:      milestoneID,
		Locked:           dto.Locked,
		ActiveLockReason: copyStringPtr(dto.ActiveLockReason),
		CreatedAt:        created,
		UpdatedAt:        updated,
		ClosedAt:         closedAt,
		Provider:         prov,
	}, nil
}

// MapPullRequest projects a GitHub PullRequestDTO (list or detail response) into the core v1 schema.
// Detail-only volatile fields are intentionally excluded per D-4.
func MapPullRequest(dto PullRequestDTO, issueID string) (archive.PullRequest, error) {
	if err := archive.ValidateNativeID(issueID); err != nil {
		return archive.PullRequest{}, fmt.Errorf("pull_request #%d provider.issue_id: %w", dto.Number, err)
	}
	created, err := NormalizeTimestamp(dto.CreatedAt, fmt.Sprintf("pull_request #%d created_at", dto.Number))
	if err != nil {
		return archive.PullRequest{}, err
	}
	updated, err := NormalizeTimestamp(dto.UpdatedAt, fmt.Sprintf("pull_request #%d updated_at", dto.Number))
	if err != nil {
		return archive.PullRequest{}, err
	}
	closedAt, err := NormalizeNullableTimestamp(dto.ClosedAt, fmt.Sprintf("pull_request #%d closed_at", dto.Number))
	if err != nil {
		return archive.PullRequest{}, err
	}
	mergedAt, err := NormalizeNullableTimestamp(dto.MergedAt, fmt.Sprintf("pull_request #%d merged_at", dto.Number))
	if err != nil {
		return archive.PullRequest{}, err
	}
	var milestoneID *string
	if dto.Milestone != nil {
		id := dto.Milestone.ID.String()
		milestoneID = &id
	}
	return archive.PullRequest{
		FormatVersion:      archive.FormatVersion,
		Kind:               archive.KindPullRequest,
		ID:                 dto.ID.String(),
		NodeID:             dto.NodeID,
		Number:             dto.Number,
		URL:                firstNonEmpty(dto.HTMLURL, dto.URL),
		Title:              dto.Title,
		Body:               copyStringPtr(dto.Body),
		State:              dto.State,
		Draft:              dto.Draft,
		Author:             mapActor(dto.User),
		Assignees:          mapActors(dto.Assignees),
		RequestedReviewers: mapActors(dto.RequestedReviewers),
		RequestedTeams:     mapTeams(dto.RequestedTeams),
		LabelIDs:           mapLabelIDs(dto.Labels),
		MilestoneID:        milestoneID,
		Locked:             dto.Locked,
		ActiveLockReason:   copyStringPtr(dto.ActiveLockReason),
		CreatedAt:          created,
		UpdatedAt:          updated,
		ClosedAt:           closedAt,
		MergedAt:           mergedAt,
		MergeCommitSHA:     copyStringPtr(dto.MergeCommitSHA),
		Base:               mapGitRef(dto.Base),
		Head:               mapGitRef(dto.Head),
		Provider: archive.PullRequestProvider{
			IssueID:           issueID,
			AuthorAssociation: dto.AuthorAssociation,
		},
	}, nil
}

// MapIssueComment converts a GitHub IssueCommentDTO to a canonical v1 IssueComment.
func MapIssueComment(dto IssueCommentDTO, parent archive.ParentRef) (archive.IssueComment, error) {
	created, err := NormalizeTimestamp(dto.CreatedAt, fmt.Sprintf("issue_comment %s created_at", dto.ID))
	if err != nil {
		return archive.IssueComment{}, err
	}
	updated, err := NormalizeTimestamp(dto.UpdatedAt, fmt.Sprintf("issue_comment %s updated_at", dto.ID))
	if err != nil {
		return archive.IssueComment{}, err
	}
	var prov *archive.CommentProvider
	if dto.AuthorAssociation != "" {
		prov = &archive.CommentProvider{AuthorAssociation: dto.AuthorAssociation}
	}
	return archive.IssueComment{
		FormatVersion: archive.FormatVersion,
		Kind:          archive.KindIssueComment,
		ID:            dto.ID.String(),
		NodeID:        dto.NodeID,
		URL:           firstNonEmpty(dto.HTMLURL, dto.URL),
		Parent:        parent,
		Author:        mapActor(dto.User),
		Body:          copyStringPtr(dto.Body),
		CreatedAt:     created,
		UpdatedAt:     updated,
		Provider:      prov,
	}, nil
}

// MapReview converts a submitted GitHub ReviewDTO to a canonical v1 Review.
// Private PENDING reviews and unknown states are rejected.
func MapReview(dto ReviewDTO, parent archive.ParentRef) (archive.Review, error) {
	switch dto.State {
	case "APPROVED", "CHANGES_REQUESTED", "COMMENTED", "DISMISSED":
	default:
		return archive.Review{}, fmt.Errorf("review %s has disallowed state %q", dto.ID, dto.State)
	}
	submitted, err := NormalizeNullableTimestamp(dto.SubmittedAt, fmt.Sprintf("review %s submitted_at", dto.ID))
	if err != nil {
		return archive.Review{}, err
	}
	var prov *archive.CommentProvider
	if dto.AuthorAssociation != "" {
		prov = &archive.CommentProvider{AuthorAssociation: dto.AuthorAssociation}
	}
	return archive.Review{
		FormatVersion: archive.FormatVersion,
		Kind:          archive.KindReview,
		ID:            dto.ID.String(),
		NodeID:        dto.NodeID,
		URL:           firstNonEmpty(dto.HTMLURL, dto.URL),
		Parent:        parent,
		Author:        mapActor(dto.User),
		Body:          copyStringPtr(dto.Body),
		State:         dto.State,
		CommitID:      copyStringPtr(dto.CommitID),
		SubmittedAt:   submitted,
		Provider:      prov,
	}, nil
}

// MapReviewComment converts a GitHub ReviewCommentDTO to a canonical v1 ReviewComment.
func MapReviewComment(dto ReviewCommentDTO, parent archive.ParentRef) (archive.ReviewComment, error) {
	created, err := NormalizeTimestamp(dto.CreatedAt, fmt.Sprintf("review_comment %s created_at", dto.ID))
	if err != nil {
		return archive.ReviewComment{}, err
	}
	updated, err := NormalizeTimestamp(dto.UpdatedAt, fmt.Sprintf("review_comment %s updated_at", dto.ID))
	if err != nil {
		return archive.ReviewComment{}, err
	}
	var prov *archive.CommentProvider
	if dto.AuthorAssociation != "" {
		prov = &archive.CommentProvider{AuthorAssociation: dto.AuthorAssociation}
	}
	return archive.ReviewComment{
		FormatVersion:    archive.FormatVersion,
		Kind:             archive.KindReviewComment,
		ID:               dto.ID.String(),
		NodeID:           dto.NodeID,
		URL:              firstNonEmpty(dto.HTMLURL, dto.URL),
		Parent:           parent,
		ReviewID:         FlexibleIDPtr(dto.PullRequestReviewID),
		InReplyToID:      FlexibleIDPtr(dto.InReplyToID),
		Author:           mapActor(dto.User),
		Body:             copyStringPtr(dto.Body),
		Path:             dto.Path,
		DiffHunk:         dto.DiffHunk,
		CommitID:         copyStringPtr(dto.CommitID),
		OriginalCommitID: copyStringPtr(dto.OriginalCommitID),
		Line:             copyInt64Ptr(dto.Line),
		OriginalLine:     copyInt64Ptr(dto.OriginalLine),
		StartLine:        copyInt64Ptr(dto.StartLine),
		OriginalStart:    copyInt64Ptr(dto.OriginalStartLine),
		Side:             copyStringPtr(dto.Side),
		StartSide:        copyStringPtr(dto.StartSide),
		Position:         copyInt64Ptr(dto.Position),
		OriginalPosition: copyInt64Ptr(dto.OriginalPosition),
		SubjectType:      copyStringPtr(dto.SubjectType),
		CreatedAt:        created,
		UpdatedAt:        updated,
		Provider:         prov,
	}, nil
}

func copyStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
