package archive

import "encoding/json"

// Origin identifies the forge repository bound to an archive.
type Origin struct {
	Provider     string                     `json:"provider"`
	Instance     string                     `json:"instance"`
	RepositoryID string                     `json:"repository_id"`
	OwnerID      string                     `json:"owner_id"`
	Slug         string                     `json:"slug"`
	Aliases      []string                   `json:"aliases,omitempty"`
	Visibility   string                     `json:"visibility"`
	Extra        map[string]json.RawMessage `json:"-"`
}

// Producer identifies the tool that wrote a snapshot.
type Producer struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// FeatureFlags records repository feature availability observed at capture time.
type FeatureFlags struct {
	HasIssues       bool `json:"has_issues"`
	HasPullRequests bool `json:"has_pull_requests"`
}

// AccessContext describes the non-secret access class used during collection.
type AccessContext struct {
	Class    string       `json:"class"`
	Features FeatureFlags `json:"features"`
}

// RunWindow describes the observation window of a snapshot run.
type RunWindow struct {
	Mode           string         `json:"mode"`
	Start          string         `json:"start"`
	End            string         `json:"end"`
	OverlapSeconds int            `json:"overlap_seconds"`
	Filters        map[string]any `json:"filters,omitempty"`
}

// FamilyCoverage records independent coverage and checkpoint metadata for one family.
type FamilyCoverage struct {
	Mode                 string  `json:"mode"`
	From                 *string `json:"from,omitempty"`
	Checkpoint           *string `json:"checkpoint,omitempty"`
	LastFull             *string `json:"last_full,omitempty"`
	Pages                *int    `json:"pages,omitempty"`
	Seen                 *int    `json:"seen,omitempty"`
	Stored               int     `json:"stored"`
	ParentsScanned       *int    `json:"parents_scanned,omitempty"`
	ScannedParentNumbers []int64 `json:"scanned_parent_numbers,omitempty"`
	KnownParents         *int    `json:"known_parents,omitempty"`
	RecoveredGaps        int     `json:"recovered_gaps"`
	ExclusionReason      *string `json:"exclusion_reason,omitempty"`
}

// UnconfirmedRecord marks a previously archived record not confirmed by the latest scan.
type UnconfirmedRecord struct {
	Path     string `json:"path"`
	Since    string `json:"since"`
	LastSeen string `json:"last_seen"`
	Reason   string `json:"reason"`
	Evidence string `json:"evidence"`
}

// MarkdownConfig declares how derived Markdown views are generated.
type MarkdownConfig struct {
	Mode string `json:"mode"`
}

// Manifest is the canonical root metadata file for an archive snapshot.
// It deliberately omits any global "complete" boolean; integrity and completeness are distinct.
type Manifest struct {
	FormatVersion int                        `json:"format_version"`
	Producer      Producer                   `json:"producer"`
	Origin        Origin                     `json:"origin"`
	APIVersion    string                     `json:"api_version"`
	Access        AccessContext              `json:"access"`
	Run           RunWindow                  `json:"run"`
	Coverage      map[string]FamilyCoverage  `json:"coverage"`
	Unconfirmed   []UnconfirmedRecord        `json:"unconfirmed"`
	Limitations   []string                   `json:"limitations"`
	Markdown      MarkdownConfig             `json:"markdown"`
	Extra         map[string]json.RawMessage `json:"-"`
}

// Actor identifies a forge user or bot. Native ID is stored as a decimal or opaque string.
type Actor struct {
	ID     string `json:"id"`
	Login  string `json:"login"`
	Type   string `json:"type"`
	NodeID string `json:"node_id,omitempty"`
}

// TeamRef identifies a requested review team.
type TeamRef struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// RepoRef identifies a head or base repository reference on a pull request.
type RepoRef struct {
	ID       string `json:"id"`
	FullName string `json:"full_name"`
	Private  bool   `json:"private"`
}

// GitRef identifies a branch/commit endpoint of a pull request. Repo may be null for deleted forks.
type GitRef struct {
	Ref   string   `json:"ref"`
	SHA   string   `json:"sha"`
	Label string   `json:"label"`
	Repo  *RepoRef `json:"repo"`
}

// ParentRef links child records to an issue or pull request by kind, number, and native ID.
type ParentRef struct {
	Kind   string `json:"kind"`
	Number int64  `json:"number"`
	ID     string `json:"id"`
}

// PatchArtifact records metadata for an optional stored pull request patch file.
type PatchArtifact struct {
	Path       string `json:"path"`
	MediaType  string `json:"media_type"`
	BaseSHA    string `json:"base_sha"`
	HeadSHA    string `json:"head_sha"`
	ObservedAt string `json:"observed_at"`
	ByteLength int64  `json:"byte_length"`
	SHA256     string `json:"sha256"`
	State      string `json:"state"`
}

// IssueProvider holds provider-specific fields for an issue.
type IssueProvider struct {
	AuthorAssociation string `json:"author_association,omitempty"`
}

// PullRequestProvider holds provider-specific fields for a pull request.
// IssueID preserves GitHub's separate issue-table native ID for the pull request.
type PullRequestProvider struct {
	IssueID           string         `json:"issue_id"`
	AuthorAssociation string         `json:"author_association,omitempty"`
	Patch             *PatchArtifact `json:"patch,omitempty"`
}

// CommentProvider holds provider-specific fields for comments and reviews.
type CommentProvider struct {
	AuthorAssociation string `json:"author_association,omitempty"`
}

// Label is a canonical repository label definition.
type Label struct {
	FormatVersion int                        `json:"format_version"`
	Kind          string                     `json:"kind"`
	ID            string                     `json:"id"`
	NodeID        string                     `json:"node_id,omitempty"`
	URL           string                     `json:"url,omitempty"`
	Name          string                     `json:"name"`
	Description   *string                    `json:"description"`
	Color         string                     `json:"color"`
	Default       bool                       `json:"default"`
	Archived      *bool                      `json:"archived"`
	Extra         map[string]json.RawMessage `json:"-"`
}

// Milestone is a canonical repository milestone definition.
type Milestone struct {
	FormatVersion int                        `json:"format_version"`
	Kind          string                     `json:"kind"`
	ID            string                     `json:"id"`
	NodeID        string                     `json:"node_id,omitempty"`
	URL           string                     `json:"url,omitempty"`
	Number        int64                      `json:"number"`
	Title         string                     `json:"title"`
	Description   *string                    `json:"description"`
	State         string                     `json:"state"`
	Author        *Actor                     `json:"author"`
	CreatedAt     string                     `json:"created_at"`
	UpdatedAt     string                     `json:"updated_at"`
	DueOn         *string                    `json:"due_on"`
	ClosedAt      *string                    `json:"closed_at"`
	Extra         map[string]json.RawMessage `json:"-"`
}

// Issue is a canonical repository issue record (excluding pull requests).
type Issue struct {
	FormatVersion    int                        `json:"format_version"`
	Kind             string                     `json:"kind"`
	ID               string                     `json:"id"`
	NodeID           string                     `json:"node_id,omitempty"`
	Number           int64                      `json:"number"`
	URL              string                     `json:"url"`
	Title            string                     `json:"title"`
	Body             *string                    `json:"body"`
	State            string                     `json:"state"`
	StateReason      *string                    `json:"state_reason"`
	Author           *Actor                     `json:"author"`
	Assignees        []Actor                    `json:"assignees"`
	LabelIDs         []string                   `json:"label_ids"`
	MilestoneID      *string                    `json:"milestone_id"`
	Locked           bool                       `json:"locked"`
	ActiveLockReason *string                    `json:"active_lock_reason"`
	CreatedAt        string                     `json:"created_at"`
	UpdatedAt        string                     `json:"updated_at"`
	ClosedAt         *string                    `json:"closed_at"`
	Provider         *IssueProvider             `json:"provider,omitempty"`
	Extra            map[string]json.RawMessage `json:"-"`
}

// PullRequest is a canonical pull request record projected from list fields.
// Detail-only volatile fields (merged, merged_by, mergeable, stats) are intentionally omitted.
type PullRequest struct {
	FormatVersion      int                        `json:"format_version"`
	Kind               string                     `json:"kind"`
	ID                 string                     `json:"id"`
	NodeID             string                     `json:"node_id,omitempty"`
	Number             int64                      `json:"number"`
	URL                string                     `json:"url"`
	Title              string                     `json:"title"`
	Body               *string                    `json:"body"`
	State              string                     `json:"state"`
	Draft              bool                       `json:"draft"`
	Author             *Actor                     `json:"author"`
	Assignees          []Actor                    `json:"assignees"`
	RequestedReviewers []Actor                    `json:"requested_reviewers"`
	RequestedTeams     []TeamRef                  `json:"requested_teams"`
	LabelIDs           []string                   `json:"label_ids"`
	MilestoneID        *string                    `json:"milestone_id"`
	Locked             bool                       `json:"locked"`
	ActiveLockReason   *string                    `json:"active_lock_reason"`
	CreatedAt          string                     `json:"created_at"`
	UpdatedAt          string                     `json:"updated_at"`
	ClosedAt           *string                    `json:"closed_at"`
	MergedAt           *string                    `json:"merged_at"`
	MergeCommitSHA     *string                    `json:"merge_commit_sha"`
	Base               GitRef                     `json:"base"`
	Head               GitRef                     `json:"head"`
	Provider           PullRequestProvider        `json:"provider"`
	Extra              map[string]json.RawMessage `json:"-"`
}

// IssueComment is an ordinary conversation comment on an issue or pull request.
type IssueComment struct {
	FormatVersion int                        `json:"format_version"`
	Kind          string                     `json:"kind"`
	ID            string                     `json:"id"`
	NodeID        string                     `json:"node_id,omitempty"`
	URL           string                     `json:"url"`
	Parent        ParentRef                  `json:"parent"`
	Author        *Actor                     `json:"author"`
	Body          *string                    `json:"body"`
	CreatedAt     string                     `json:"created_at"`
	UpdatedAt     string                     `json:"updated_at"`
	Provider      *CommentProvider           `json:"provider,omitempty"`
	Extra         map[string]json.RawMessage `json:"-"`
}

// Review is a submitted pull request review. Private pending reviews are excluded from v1.
type Review struct {
	FormatVersion int                        `json:"format_version"`
	Kind          string                     `json:"kind"`
	ID            string                     `json:"id"`
	NodeID        string                     `json:"node_id,omitempty"`
	URL           string                     `json:"url"`
	Parent        ParentRef                  `json:"parent"`
	Author        *Actor                     `json:"author"`
	Body          *string                    `json:"body"`
	State         string                     `json:"state"`
	CommitID      *string                    `json:"commit_id"`
	SubmittedAt   *string                    `json:"submitted_at"`
	Provider      *CommentProvider           `json:"provider,omitempty"`
	Extra         map[string]json.RawMessage `json:"-"`
}

// ReviewComment is an inline pull request review comment with preserved original coordinates.
type ReviewComment struct {
	FormatVersion    int                        `json:"format_version"`
	Kind             string                     `json:"kind"`
	ID               string                     `json:"id"`
	NodeID           string                     `json:"node_id,omitempty"`
	URL              string                     `json:"url"`
	Parent           ParentRef                  `json:"parent"`
	ReviewID         *string                    `json:"review_id"`
	InReplyToID      *string                    `json:"in_reply_to_id"`
	Author           *Actor                     `json:"author"`
	Body             *string                    `json:"body"`
	Path             string                     `json:"path"`
	DiffHunk         string                     `json:"diff_hunk"`
	CommitID         *string                    `json:"commit_id"`
	OriginalCommitID *string                    `json:"original_commit_id"`
	Line             *int64                     `json:"line"`
	OriginalLine     *int64                     `json:"original_line"`
	StartLine        *int64                     `json:"start_line"`
	OriginalStart    *int64                     `json:"original_start_line"`
	Side             *string                    `json:"side"`
	StartSide        *string                    `json:"start_side"`
	Position         *int64                     `json:"position"`
	OriginalPosition *int64                     `json:"original_position"`
	SubjectType      *string                    `json:"subject_type"`
	CreatedAt        string                     `json:"created_at"`
	UpdatedAt        string                     `json:"updated_at"`
	Provider         *CommentProvider           `json:"provider,omitempty"`
	Extra            map[string]json.RawMessage `json:"-"`
}

// RecordMeta is the minimal header shared by all archive records.
type RecordMeta struct {
	FormatVersion int    `json:"format_version"`
	Kind          string `json:"kind"`
	ID            string `json:"id"`
}
