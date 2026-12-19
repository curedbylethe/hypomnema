package github

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// FlexibleID unmarshals JSON integer or string IDs without float64 precision loss.
type FlexibleID string

// UnmarshalJSON accepts a base-10 non-negative integer token or a safe ASCII string token.
func (id *FlexibleID) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("native id must not be null or empty")
	}
	var s string
	if trimmed[0] == '"' {
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("invalid string native id: %w", err)
		}
	} else {
		for i := 0; i < len(trimmed); i++ {
			if trimmed[i] < '0' || trimmed[i] > '9' {
				return fmt.Errorf("invalid numeric native id %q", string(trimmed))
			}
		}
		s = string(trimmed)
	}
	if err := archive.ValidateNativeID(s); err != nil {
		return err
	}
	*id = FlexibleID(s)
	return nil
}

// String returns the canonical string representation of the ID.
func (id FlexibleID) String() string { return string(id) }

// FlexibleIDPtr converts a nullable FlexibleID pointer to a nullable string pointer.
func FlexibleIDPtr(p *FlexibleID) *string {
	if p == nil {
		return nil
	}
	s := string(*p)
	return &s
}

type RepoDTO struct {
	ID              FlexibleID `json:"id"`
	FullName        string     `json:"full_name"`
	Owner           ActorDTO   `json:"owner"`
	Private         bool       `json:"private"`
	Visibility      string     `json:"visibility"`
	HasIssues       bool       `json:"has_issues"`
	HasPullRequests *bool      `json:"has_pull_requests"`
}

type ActorDTO struct {
	ID     FlexibleID `json:"id"`
	Login  string     `json:"login"`
	Type   string     `json:"type"`
	NodeID string     `json:"node_id"`
}

type TeamDTO struct {
	ID   FlexibleID `json:"id"`
	Slug string     `json:"slug"`
	Name string     `json:"name"`
}

type RepoRefDTO struct {
	ID       FlexibleID `json:"id"`
	FullName string     `json:"full_name"`
	Private  bool       `json:"private"`
}

type GitRefDTO struct {
	Ref   string      `json:"ref"`
	SHA   string      `json:"sha"`
	Label string      `json:"label"`
	Repo  *RepoRefDTO `json:"repo"`
}

type LabelDTO struct {
	ID          FlexibleID `json:"id"`
	NodeID      string     `json:"node_id"`
	URL         string     `json:"url"`
	Name        string     `json:"name"`
	Description *string    `json:"description"`
	Color       string     `json:"color"`
	Default     bool       `json:"default"`
	Archived    *bool      `json:"archived"`
	ArchivedAt  *string    `json:"archived_at"`
}

type MilestoneDTO struct {
	ID          FlexibleID `json:"id"`
	NodeID      string     `json:"node_id"`
	URL         string     `json:"url"`
	HTMLURL     string     `json:"html_url"`
	Number      int64      `json:"number"`
	Title       string     `json:"title"`
	Description *string    `json:"description"`
	State       string     `json:"state"`
	Creator     *ActorDTO  `json:"creator"`
	CreatedAt   string     `json:"created_at"`
	UpdatedAt   string     `json:"updated_at"`
	DueOn       *string    `json:"due_on"`
	ClosedAt    *string    `json:"closed_at"`
}

type PullRequestMarkerDTO struct {
	URL string `json:"url"`
}

type IssueDTO struct {
	ID                FlexibleID            `json:"id"`
	NodeID            string                `json:"node_id"`
	Number            int64                 `json:"number"`
	URL               string                `json:"url"`
	HTMLURL           string                `json:"html_url"`
	Title             string                `json:"title"`
	Body              *string               `json:"body"`
	State             string                `json:"state"`
	StateReason       *string               `json:"state_reason"`
	User              *ActorDTO             `json:"user"`
	Assignees         []ActorDTO            `json:"assignees"`
	Labels            []LabelDTO            `json:"labels"`
	Milestone         *MilestoneDTO         `json:"milestone"`
	Locked            bool                  `json:"locked"`
	ActiveLockReason  *string               `json:"active_lock_reason"`
	CreatedAt         string                `json:"created_at"`
	UpdatedAt         string                `json:"updated_at"`
	ClosedAt          *string               `json:"closed_at"`
	AuthorAssociation string                `json:"author_association"`
	Comments          int                   `json:"comments"`
	PullRequest       *PullRequestMarkerDTO `json:"pull_request"`
}

type PullRequestDTO struct {
	ID                 FlexibleID    `json:"id"`
	NodeID             string        `json:"node_id"`
	Number             int64         `json:"number"`
	URL                string        `json:"url"`
	HTMLURL            string        `json:"html_url"`
	IssueURL           string        `json:"issue_url"`
	Title              string        `json:"title"`
	Body               *string       `json:"body"`
	State              string        `json:"state"`
	Draft              bool          `json:"draft"`
	User               *ActorDTO     `json:"user"`
	Assignees          []ActorDTO    `json:"assignees"`
	RequestedReviewers []ActorDTO    `json:"requested_reviewers"`
	RequestedTeams     []TeamDTO     `json:"requested_teams"`
	Labels             []LabelDTO    `json:"labels"`
	Milestone          *MilestoneDTO `json:"milestone"`
	Locked             bool          `json:"locked"`
	ActiveLockReason   *string       `json:"active_lock_reason"`
	CreatedAt          string        `json:"created_at"`
	UpdatedAt          string        `json:"updated_at"`
	ClosedAt           *string       `json:"closed_at"`
	MergedAt           *string       `json:"merged_at"`
	MergeCommitSHA     *string       `json:"merge_commit_sha"`
	Base               GitRefDTO     `json:"base"`
	Head               GitRefDTO     `json:"head"`
	AuthorAssociation  string        `json:"author_association"`
}

type IssueCommentDTO struct {
	ID                FlexibleID `json:"id"`
	NodeID            string     `json:"node_id"`
	URL               string     `json:"url"`
	HTMLURL           string     `json:"html_url"`
	IssueURL          string     `json:"issue_url"`
	User              *ActorDTO  `json:"user"`
	Body              *string    `json:"body"`
	CreatedAt         string     `json:"created_at"`
	UpdatedAt         string     `json:"updated_at"`
	AuthorAssociation string     `json:"author_association"`
}

type ReviewDTO struct {
	ID                FlexibleID `json:"id"`
	NodeID            string     `json:"node_id"`
	URL               string     `json:"url"`
	HTMLURL           string     `json:"html_url"`
	PullRequestURL    string     `json:"pull_request_url"`
	User              *ActorDTO  `json:"user"`
	Body              *string    `json:"body"`
	State             string     `json:"state"`
	CommitID          *string    `json:"commit_id"`
	SubmittedAt       *string    `json:"submitted_at"`
	AuthorAssociation string     `json:"author_association"`
}

type ReviewCommentDTO struct {
	ID                  FlexibleID  `json:"id"`
	NodeID              string      `json:"node_id"`
	URL                 string      `json:"url"`
	HTMLURL             string      `json:"html_url"`
	PullRequestURL      string      `json:"pull_request_url"`
	PullRequestReviewID *FlexibleID `json:"pull_request_review_id"`
	InReplyToID         *FlexibleID `json:"in_reply_to_id"`
	User                *ActorDTO   `json:"user"`
	Body                *string     `json:"body"`
	Path                string      `json:"path"`
	DiffHunk            string      `json:"diff_hunk"`
	CommitID            *string     `json:"commit_id"`
	OriginalCommitID    *string     `json:"original_commit_id"`
	Line                *int64      `json:"line"`
	OriginalLine        *int64      `json:"original_line"`
	StartLine           *int64      `json:"start_line"`
	OriginalStartLine   *int64      `json:"original_start_line"`
	Side                *string     `json:"side"`
	StartSide           *string     `json:"start_side"`
	Position            *int64      `json:"position"`
	OriginalPosition    *int64      `json:"original_position"`
	SubjectType         *string     `json:"subject_type"`
	CreatedAt           string      `json:"created_at"`
	UpdatedAt           string      `json:"updated_at"`
	AuthorAssociation   string      `json:"author_association"`
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
