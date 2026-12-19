package archive

import "errors"

const (
	// FormatVersion is the canonical archive schema major version.
	FormatVersion = 1

	// ArchiveBranch is the independent orphan branch name inside the source repository.
	ArchiveBranch = "forge-history"

	// ArchiveRef is the full Git reference name for the archive branch.
	ArchiveRef = "refs/heads/forge-history"

	// ManifestPath is the path to the root archive manifest.
	ManifestPath = "manifest.json"

	// RootReadmePath is the path to the generated root README.
	RootReadmePath = "README.md"

	// SchemaManifestPath is the path to the embedded v1 manifest JSON Schema.
	SchemaManifestPath = "schemas/1/manifest.json"

	// SchemaRecordPath is the path to the embedded v1 record JSON Schema.
	SchemaRecordPath = "schemas/1/record.json"

	// MarkdownModeCompleteTranscript renders full, safely escaped conversation transcripts.
	MarkdownModeCompleteTranscript = "complete_transcript"

	// DefaultProducerName identifies archives created by Hypomnema.
	DefaultProducerName = "hypomnema"

	// Record kind constants.
	KindLabel         = "label"
	KindMilestone     = "milestone"
	KindIssue         = "issue"
	KindPullRequest   = "pull_request"
	KindIssueComment  = "issue_comment"
	KindReview        = "review"
	KindReviewComment = "review_comment"
)

// RequiredCoverageFamilies lists every coverage family that a v1 manifest must report.
var RequiredCoverageFamilies = []string{
	"issues",
	"pulls",
	"issue_comments",
	"reviews",
	"review_comments",
	"labels",
	"milestones",
	"patches",
}

// Sentinel errors for M0 contract validation and decoding.
var (
	ErrUnsupportedVersion = errors.New("unsupported archive format version")
	ErrInvalidJSON        = errors.New("invalid JSON")
	ErrDuplicateKey       = errors.New("duplicate JSON object key")
	ErrInvalidUTF8        = errors.New("invalid UTF-8")
	ErrInvalidPath        = errors.New("invalid archive path")
	ErrValidation         = errors.New("archive validation failed")
	ErrAdditiveFieldLoss  = errors.New("additive unknown field would be discarded on rewrite")
)
