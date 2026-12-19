package archive

import (
	"fmt"
	"path"
	"strconv"
	"strings"
)

// ValidateNativeID checks that a native provider ID is a safe single path segment.
// Native IDs are decimal strings or opaque safe tokens (ASCII letters, digits, '-', '_').
func ValidateNativeID(id string) error {
	if id == "" || len(id) > 128 {
		return fmt.Errorf("%w: native id must be 1..128 bytes, got %q", ErrInvalidPath, id)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-' || c == '_'
		if !ok {
			return fmt.Errorf("%w: native id %q contains invalid byte %q", ErrInvalidPath, id, c)
		}
	}
	return nil
}

// ValidateNumber checks that an issue, pull request, or milestone display number is positive.
func ValidateNumber(n int64) error {
	if n <= 0 {
		return fmt.Errorf("%w: display number must be > 0, got %d", ErrInvalidPath, n)
	}
	return nil
}

// ValidateArchivePath checks that p is a normalized, relative, slash-separated safe archive path.
func ValidateArchivePath(p string) error {
	if p == "" {
		return fmt.Errorf("%w: empty path", ErrInvalidPath)
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) {
		return fmt.Errorf("%w: unsafe path %q", ErrInvalidPath, p)
	}
	if path.Clean(p) != p {
		return fmt.Errorf("%w: non-canonical path %q", ErrInvalidPath, p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: invalid segment in %q", ErrInvalidPath, p)
		}
	}
	return nil
}

func LabelPath(id string) string     { return fmt.Sprintf("labels/%s.json", id) }
func MilestonePath(id string) string { return fmt.Sprintf("milestones/%s.json", id) }

func IssueRecordPath(number int64) string { return fmt.Sprintf("issues/%d/record.json", number) }
func IssueReadmePath(number int64) string { return fmt.Sprintf("issues/%d/README.md", number) }

func PullRecordPath(number int64) string { return fmt.Sprintf("pulls/%d/record.json", number) }
func PullReadmePath(number int64) string { return fmt.Sprintf("pulls/%d/README.md", number) }
func PullReviewPath(number int64, id string) string {
	return fmt.Sprintf("pulls/%d/reviews/%s.json", number, id)
}
func PullReviewCommentPath(number int64, id string) string {
	return fmt.Sprintf("pulls/%d/review-comments/%s.json", number, id)
}
func PullPatchPath(number int64) string { return fmt.Sprintf("pulls/%d/change.patch", number) }

// IssueCommentPath returns the deterministic path for an issue or pull request comment.
func IssueCommentPath(parentKind string, parentNumber int64, id string) (string, error) {
	switch parentKind {
	case KindIssue:
		return fmt.Sprintf("issues/%d/comments/%s.json", parentNumber, id), nil
	case KindPullRequest:
		return fmt.Sprintf("pulls/%d/comments/%s.json", parentNumber, id), nil
	default:
		return "", fmt.Errorf("%w: invalid comment parent kind %q", ErrInvalidPath, parentKind)
	}
}

// PathCategory identifies the structural role of a file inside an archive tree.
type PathCategory int

const (
	PathUnknown PathCategory = iota
	PathRootReadme
	PathManifest
	PathSchema
	PathLabel
	PathMilestone
	PathIssueRecord
	PathIssueReadme
	PathIssueComment
	PathPullRecord
	PathPullReadme
	PathPullComment
	PathPullReview
	PathPullReviewComment
	PathPullPatch
)

// ParsedPath holds the classified structure extracted from a canonical archive path.
type ParsedPath struct {
	Category     PathCategory
	ParentNumber int64
	ID           string
}

func parsePositiveNumber(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	// Reject leading zeros (e.g. "042") to preserve canonical paths.
	if strconv.FormatInt(n, 10) != s {
		return 0, false
	}
	return n, true
}

func stripJSONExt(name string) (string, bool) {
	if !strings.HasSuffix(name, ".json") {
		return "", false
	}
	id := strings.TrimSuffix(name, ".json")
	if ValidateNativeID(id) != nil {
		return "", false
	}
	return id, true
}

// ClassifyPath parses a canonical archive path into its category, parent number, and native ID.
func ClassifyPath(p string) (ParsedPath, error) {
	if err := ValidateArchivePath(p); err != nil {
		return ParsedPath{}, err
	}
	switch p {
	case RootReadmePath:
		return ParsedPath{Category: PathRootReadme}, nil
	case ManifestPath:
		return ParsedPath{Category: PathManifest}, nil
	case SchemaManifestPath, SchemaRecordPath:
		return ParsedPath{Category: PathSchema}, nil
	}

	parts := strings.Split(p, "/")
	switch len(parts) {
	case 2:
		if parts[0] == "labels" {
			if id, ok := stripJSONExt(parts[1]); ok {
				return ParsedPath{Category: PathLabel, ID: id}, nil
			}
		}
		if parts[0] == "milestones" {
			if id, ok := stripJSONExt(parts[1]); ok {
				return ParsedPath{Category: PathMilestone, ID: id}, nil
			}
		}
	case 3:
		num, ok := parsePositiveNumber(parts[1])
		if !ok {
			return ParsedPath{}, fmt.Errorf("%w: invalid number segment in %q", ErrInvalidPath, p)
		}
		switch parts[0] {
		case "issues":
			switch parts[2] {
			case "record.json":
				return ParsedPath{Category: PathIssueRecord, ParentNumber: num}, nil
			case "README.md":
				return ParsedPath{Category: PathIssueReadme, ParentNumber: num}, nil
			}
		case "pulls":
			switch parts[2] {
			case "record.json":
				return ParsedPath{Category: PathPullRecord, ParentNumber: num}, nil
			case "README.md":
				return ParsedPath{Category: PathPullReadme, ParentNumber: num}, nil
			case "change.patch":
				return ParsedPath{Category: PathPullPatch, ParentNumber: num}, nil
			}
		}
	case 4:
		num, ok := parsePositiveNumber(parts[1])
		if !ok {
			return ParsedPath{}, fmt.Errorf("%w: invalid number segment in %q", ErrInvalidPath, p)
		}
		id, ok := stripJSONExt(parts[3])
		if !ok {
			return ParsedPath{}, fmt.Errorf("%w: invalid record filename in %q", ErrInvalidPath, p)
		}
		switch parts[0] {
		case "issues":
			if parts[2] == "comments" {
				return ParsedPath{Category: PathIssueComment, ParentNumber: num, ID: id}, nil
			}
		case "pulls":
			switch parts[2] {
			case "comments":
				return ParsedPath{Category: PathPullComment, ParentNumber: num, ID: id}, nil
			case "reviews":
				return ParsedPath{Category: PathPullReview, ParentNumber: num, ID: id}, nil
			case "review-comments":
				return ParsedPath{Category: PathPullReviewComment, ParentNumber: num, ID: id}, nil
			}
		}
	}

	return ParsedPath{}, fmt.Errorf("%w: unrecognized archive path %q", ErrInvalidPath, p)
}

// IsCanonicalRecordPath returns true if p addresses a JSON record (not manifest, schema, README, or patch).
func IsCanonicalRecordPath(p string) bool {
	parsed, err := ClassifyPath(p)
	if err != nil {
		return false
	}
	switch parsed.Category {
	case PathLabel, PathMilestone, PathIssueRecord, PathIssueComment, PathPullRecord, PathPullComment, PathPullReview, PathPullReviewComment:
		return true
	default:
		return false
	}
}
