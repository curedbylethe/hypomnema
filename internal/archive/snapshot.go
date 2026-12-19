package archive

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
)

// RenderTree canonicalizes and validates s, then renders the full deterministic file map
// containing manifest, embedded schemas, canonical JSON records, optional patches, and Markdown transcripts.
func RenderTree(s *Snapshot) (map[string][]byte, error) {
	s.Canonicalize()
	if err := s.Validate(); err != nil {
		return nil, err
	}

	files := make(map[string][]byte)
	for p, data := range EmbeddedSchemas() {
		files[p] = data
	}

	manifestBytes, err := MarshalCanonicalWithExtra(s.Manifest, s.Manifest.Extra)
	if err != nil {
		return nil, fmt.Errorf("marshal manifest: %w", err)
	}
	files[ManifestPath] = manifestBytes

	for i := range s.Labels {
		b, err := MarshalCanonicalWithExtra(s.Labels[i], s.Labels[i].Extra)
		if err != nil {
			return nil, fmt.Errorf("marshal label %s: %w", s.Labels[i].ID, err)
		}
		files[LabelPath(s.Labels[i].ID)] = b
	}
	for i := range s.Milestones {
		b, err := MarshalCanonicalWithExtra(s.Milestones[i], s.Milestones[i].Extra)
		if err != nil {
			return nil, fmt.Errorf("marshal milestone %s: %w", s.Milestones[i].ID, err)
		}
		files[MilestonePath(s.Milestones[i].ID)] = b
	}
	for i := range s.Issues {
		b, err := MarshalCanonicalWithExtra(s.Issues[i], s.Issues[i].Extra)
		if err != nil {
			return nil, fmt.Errorf("marshal issue #%d: %w", s.Issues[i].Number, err)
		}
		files[IssueRecordPath(s.Issues[i].Number)] = b
		files[IssueReadmePath(s.Issues[i].Number)] = RenderIssueREADME(s, &s.Issues[i])
	}
	for i := range s.PullRequests {
		b, err := MarshalCanonicalWithExtra(s.PullRequests[i], s.PullRequests[i].Extra)
		if err != nil {
			return nil, fmt.Errorf("marshal pull_request #%d: %w", s.PullRequests[i].Number, err)
		}
		files[PullRecordPath(s.PullRequests[i].Number)] = b
		files[PullReadmePath(s.PullRequests[i].Number)] = RenderPullREADME(s, &s.PullRequests[i])
	}
	for num, data := range s.Patches {
		files[PullPatchPath(num)] = append([]byte(nil), data...)
	}
	for i := range s.IssueComments {
		c := &s.IssueComments[i]
		p, err := IssueCommentPath(c.Parent.Kind, c.Parent.Number, c.ID)
		if err != nil {
			return nil, err
		}
		b, err := MarshalCanonicalWithExtra(c, c.Extra)
		if err != nil {
			return nil, fmt.Errorf("marshal issue_comment %s: %w", c.ID, err)
		}
		files[p] = b
	}
	for i := range s.Reviews {
		r := &s.Reviews[i]
		b, err := MarshalCanonicalWithExtra(r, r.Extra)
		if err != nil {
			return nil, fmt.Errorf("marshal review %s: %w", r.ID, err)
		}
		files[PullReviewPath(r.Parent.Number, r.ID)] = b
	}
	for i := range s.ReviewComments {
		rc := &s.ReviewComments[i]
		b, err := MarshalCanonicalWithExtra(rc, rc.Extra)
		if err != nil {
			return nil, fmt.Errorf("marshal review_comment %s: %w", rc.ID, err)
		}
		files[PullReviewCommentPath(rc.Parent.Number, rc.ID)] = b
	}

	files[RootReadmePath] = RenderRootREADME(s)
	return files, nil
}

// ParseAndValidateTree strictly decodes every file in files, verifies embedded schemas,
// path-to-ID agreement, relational invariants, and byte-for-byte generated Markdown views.
func ParseAndValidateTree(files map[string][]byte) (*Snapshot, ValidationDetails, error) {
	return parseTree(files, true)
}

func parseTree(files map[string][]byte, verifyDerived bool) (*Snapshot, ValidationDetails, error) {
	var details ValidationDetails
	snap := &Snapshot{Patches: make(map[int64][]byte)}

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	hasManifest := false
	seenSchemas := make(map[string]bool)
	recordAdditive := func(p string, extra map[string]json.RawMessage) {
		if len(extra) > 0 {
			details.HasAdditiveFields = true
			details.AdditiveFiles = append(details.AdditiveFiles, p)
		}
	}

	for _, p := range paths {
		parsed, err := ClassifyPath(p)
		if err != nil {
			return nil, details, err
		}
		raw := files[p]

		switch parsed.Category {
		case PathManifest:
			if err := CheckRequiredKeys(raw,
				[]string{"format_version", "producer", "origin", "api_version", "access", "run", "coverage", "unconfirmed", "limitations", "markdown"},
				[]string{"format_version", "producer", "origin", "api_version", "access", "run", "coverage", "unconfirmed", "limitations", "markdown"},
			); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if err := validateManifestNestedRaw(raw); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			extra, err := DecodeStrict(raw, &snap.Manifest)
			if err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			snap.Manifest.Extra = extra
			recordAdditive(p, extra)
			hasManifest = true

		case PathSchema:
			if verifyDerived {
				if err := VerifySchemaFile(p, raw); err != nil {
					return nil, details, err
				}
			}
			seenSchemas[p] = true

		case PathRootReadme, PathIssueReadme, PathPullReadme:
			// Verified byte-for-byte against RenderTree below when verifyDerived is true.

		case PathLabel:
			if err := CheckRequiredKeys(raw,
				[]string{"format_version", "kind", "id", "name", "description", "color", "default", "archived"},
				[]string{"format_version", "kind", "id", "name", "color", "default", "node_id", "url"},
			); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			var rec Label
			extra, err := DecodeStrict(raw, &rec)
			if err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if rec.ID != parsed.ID {
				return nil, details, fmt.Errorf("%w: %s contains id %q", ErrValidation, p, rec.ID)
			}
			rec.Extra = extra
			recordAdditive(p, extra)
			snap.Labels = append(snap.Labels, rec)

		case PathMilestone:
			if err := CheckRequiredKeys(raw,
				[]string{"format_version", "kind", "id", "number", "title", "description", "state", "author", "created_at", "updated_at", "due_on", "closed_at"},
				[]string{"format_version", "kind", "id", "number", "title", "state", "created_at", "updated_at", "node_id", "url"},
			); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			var rec Milestone
			extra, err := DecodeStrict(raw, &rec)
			if err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if rec.ID != parsed.ID {
				return nil, details, fmt.Errorf("%w: %s contains id %q", ErrValidation, p, rec.ID)
			}
			rec.Extra = extra
			recordAdditive(p, extra)
			snap.Milestones = append(snap.Milestones, rec)

		case PathIssueRecord:
			if err := CheckRequiredKeys(raw,
				[]string{"format_version", "kind", "id", "number", "url", "title", "body", "state", "state_reason", "author", "assignees", "label_ids", "milestone_id", "locked", "active_lock_reason", "created_at", "updated_at", "closed_at"},
				[]string{"format_version", "kind", "id", "number", "url", "title", "state", "assignees", "label_ids", "locked", "created_at", "updated_at", "provider", "node_id"},
			); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			var rec Issue
			extra, err := DecodeStrict(raw, &rec)
			if err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if rec.Number != parsed.ParentNumber {
				return nil, details, fmt.Errorf("%w: %s contains number %d", ErrValidation, p, rec.Number)
			}
			rec.Extra = extra
			recordAdditive(p, extra)
			snap.Issues = append(snap.Issues, rec)

		case PathPullRecord:
			if err := CheckRequiredKeys(raw,
				[]string{"format_version", "kind", "id", "number", "url", "title", "body", "state", "draft", "author", "assignees", "requested_reviewers", "requested_teams", "label_ids", "milestone_id", "locked", "active_lock_reason", "created_at", "updated_at", "closed_at", "merged_at", "merge_commit_sha", "base", "head", "provider"},
				[]string{"format_version", "kind", "id", "number", "url", "title", "state", "draft", "assignees", "requested_reviewers", "requested_teams", "label_ids", "locked", "created_at", "updated_at", "base", "head", "provider", "node_id"},
			); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if err := validatePullNestedRaw(raw); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			var rec PullRequest
			extra, err := DecodeStrict(raw, &rec)
			if err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if rec.Number != parsed.ParentNumber {
				return nil, details, fmt.Errorf("%w: %s contains number %d", ErrValidation, p, rec.Number)
			}
			rec.Extra = extra
			recordAdditive(p, extra)
			snap.PullRequests = append(snap.PullRequests, rec)

		case PathIssueComment:
			if err := CheckRequiredKeys(raw,
				[]string{"format_version", "kind", "id", "url", "parent", "author", "body", "created_at", "updated_at"},
				[]string{"format_version", "kind", "id", "url", "parent", "created_at", "updated_at", "provider", "node_id"},
			); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if err := validateParentRaw(raw); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			var rec IssueComment
			extra, err := DecodeStrict(raw, &rec)
			if err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if rec.ID != parsed.ID || rec.Parent.Kind != KindIssue || rec.Parent.Number != parsed.ParentNumber {
				return nil, details, fmt.Errorf("%w: %s mismatches parent or id", ErrValidation, p)
			}
			rec.Extra = extra
			recordAdditive(p, extra)
			snap.IssueComments = append(snap.IssueComments, rec)

		case PathPullComment:
			if err := CheckRequiredKeys(raw,
				[]string{"format_version", "kind", "id", "url", "parent", "author", "body", "created_at", "updated_at"},
				[]string{"format_version", "kind", "id", "url", "parent", "created_at", "updated_at", "provider", "node_id"},
			); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if err := validateParentRaw(raw); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			var rec IssueComment
			extra, err := DecodeStrict(raw, &rec)
			if err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if rec.ID != parsed.ID || rec.Parent.Kind != KindPullRequest || rec.Parent.Number != parsed.ParentNumber {
				return nil, details, fmt.Errorf("%w: %s mismatches parent or id", ErrValidation, p)
			}
			rec.Extra = extra
			recordAdditive(p, extra)
			snap.IssueComments = append(snap.IssueComments, rec)

		case PathPullReview:
			if err := CheckRequiredKeys(raw,
				[]string{"format_version", "kind", "id", "url", "parent", "author", "body", "state", "commit_id", "submitted_at"},
				[]string{"format_version", "kind", "id", "url", "parent", "state", "provider", "node_id"},
			); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if err := validateParentRaw(raw); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			var rec Review
			extra, err := DecodeStrict(raw, &rec)
			if err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if rec.ID != parsed.ID || rec.Parent.Kind != KindPullRequest || rec.Parent.Number != parsed.ParentNumber {
				return nil, details, fmt.Errorf("%w: %s mismatches parent or id", ErrValidation, p)
			}
			rec.Extra = extra
			recordAdditive(p, extra)
			snap.Reviews = append(snap.Reviews, rec)

		case PathPullReviewComment:
			if err := CheckRequiredKeys(raw,
				[]string{"format_version", "kind", "id", "url", "parent", "review_id", "in_reply_to_id", "author", "body", "path", "diff_hunk", "commit_id", "original_commit_id", "line", "original_line", "start_line", "original_start_line", "side", "start_side", "position", "original_position", "subject_type", "created_at", "updated_at"},
				[]string{"format_version", "kind", "id", "url", "parent", "path", "diff_hunk", "created_at", "updated_at", "provider", "node_id"},
			); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if err := validateParentRaw(raw); err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			var rec ReviewComment
			extra, err := DecodeStrict(raw, &rec)
			if err != nil {
				return nil, details, fmt.Errorf("%s: %w", p, err)
			}
			if rec.ID != parsed.ID || rec.Parent.Kind != KindPullRequest || rec.Parent.Number != parsed.ParentNumber {
				return nil, details, fmt.Errorf("%w: %s mismatches parent or id", ErrValidation, p)
			}
			rec.Extra = extra
			recordAdditive(p, extra)
			snap.ReviewComments = append(snap.ReviewComments, rec)

		case PathPullPatch:
			snap.Patches[parsed.ParentNumber] = append([]byte(nil), raw...)
		}
	}

	if !hasManifest {
		return nil, details, fmt.Errorf("%w: missing %s", ErrValidation, ManifestPath)
	}
	if verifyDerived {
		for _, sp := range []string{SchemaManifestPath, SchemaRecordPath} {
			if !seenSchemas[sp] {
				return nil, details, fmt.Errorf("%w: missing embedded schema %s", ErrValidation, sp)
			}
		}
	}

	expected, err := RenderTree(snap)
	if err != nil {
		return nil, details, err
	}
	if verifyDerived {
		if len(files) != len(expected) {
			return nil, details, fmt.Errorf("%w: tree has %d files, expected %d", ErrValidation, len(files), len(expected))
		}
		for p, expBytes := range expected {
			gotBytes, ok := files[p]
			if !ok {
				return nil, details, fmt.Errorf("%w: missing expected file %s", ErrValidation, p)
			}
			// Check Markdown and schemas byte-for-byte; allow canonical JSON records to carry formatting checks via equality too.
			if !bytes.Equal(gotBytes, expBytes) {
				return nil, details, fmt.Errorf("%w: file %s differs from canonical rendered output", ErrValidation, p)
			}
		}
	}
	return snap, details, nil
}

// LoadFixtureDir reads a directory of canonical JSON files (manifest + records + optional patches)
// and validates it without requiring pre-generated README.md or schemas/1/*.
func LoadFixtureDir(dir string) (*Snapshot, error) {
	files := make(map[string][]byte)
	err := filepath.WalkDir(dir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink not permitted in fixture dir: %s", ErrInvalidPath, full)
		}
		rel, err := filepath.Rel(dir, full)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		data, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		files[rel] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	snap, _, err := parseTree(files, false)
	return snap, err
}

// CheckTreeAdditivePreservation verifies that rewriting oldFiles with newFiles never drops
// unknown additive top-level or nested fields from any retained manifest or canonical record file.
func CheckTreeAdditivePreservation(oldFiles, newFiles map[string][]byte) error {
	for p, oldRaw := range oldFiles {
		newRaw, ok := newFiles[p]
		if !ok {
			continue
		}
		typ, ok := typeForPath(p)
		if !ok {
			continue
		}
		if err := CheckAdditivePreservationForType(oldRaw, newRaw, typ); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

func validateManifestNestedRaw(raw []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	if err := CheckRequiredKeys(top["producer"], []string{"name", "version"}, []string{"name", "version"}); err != nil {
		return fmt.Errorf("producer: %w", err)
	}
	if err := CheckRequiredKeys(top["origin"], []string{"provider", "instance", "repository_id", "owner_id", "slug", "visibility"}, []string{"provider", "instance", "repository_id", "owner_id", "slug", "visibility", "aliases"}); err != nil {
		return fmt.Errorf("origin: %w", err)
	}
	if err := CheckRequiredKeys(top["access"], []string{"class", "features"}, []string{"class", "features"}); err != nil {
		return fmt.Errorf("access: %w", err)
	}
	var access map[string]json.RawMessage
	if err := json.Unmarshal(top["access"], &access); err == nil {
		if err := CheckRequiredKeys(access["features"], []string{"has_issues", "has_pull_requests"}, []string{"has_issues", "has_pull_requests"}); err != nil {
			return fmt.Errorf("access.features: %w", err)
		}
	}
	if err := CheckRequiredKeys(top["run"], []string{"mode", "start", "end", "overlap_seconds"}, []string{"mode", "start", "end", "overlap_seconds", "filters"}); err != nil {
		return fmt.Errorf("run: %w", err)
	}
	var cov map[string]json.RawMessage
	if err := json.Unmarshal(top["coverage"], &cov); err != nil {
		return fmt.Errorf("coverage: %w", err)
	}
	for fam, entry := range cov {
		if err := CheckRequiredKeys(entry, []string{"mode", "stored", "recovered_gaps"}, []string{"mode", "stored", "recovered_gaps", "scanned_parent_numbers"}); err != nil {
			return fmt.Errorf("coverage.%s: %w", fam, err)
		}
	}
	var unconf []json.RawMessage
	if err := json.Unmarshal(top["unconfirmed"], &unconf); err != nil {
		return fmt.Errorf("unconfirmed: %w", err)
	}
	for i, entry := range unconf {
		if err := CheckRequiredKeys(entry, []string{"path", "since", "last_seen", "reason", "evidence"}, []string{"path", "since", "last_seen", "reason", "evidence"}); err != nil {
			return fmt.Errorf("unconfirmed[%d]: %w", i, err)
		}
	}
	if err := CheckRequiredKeys(top["markdown"], []string{"mode"}, []string{"mode"}); err != nil {
		return fmt.Errorf("markdown: %w", err)
	}
	return nil
}

func validatePullNestedRaw(raw []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	for _, refName := range []string{"base", "head"} {
		if err := CheckRequiredKeys(top[refName], []string{"ref", "sha", "label", "repo"}, []string{"ref", "sha", "label"}); err != nil {
			return fmt.Errorf("%s: %w", refName, err)
		}
		var gitRef map[string]json.RawMessage
		if err := json.Unmarshal(top[refName], &gitRef); err == nil {
			if repoRaw, ok := gitRef["repo"]; ok && !bytes.Equal(bytes.TrimSpace(repoRaw), []byte("null")) {
				if err := CheckRequiredKeys(repoRaw, []string{"id", "full_name", "private"}, []string{"id", "full_name", "private"}); err != nil {
					return fmt.Errorf("%s.repo: %w", refName, err)
				}
			}
		}
	}
	if err := CheckRequiredKeys(top["provider"], []string{"issue_id"}, []string{"issue_id"}); err != nil {
		return fmt.Errorf("provider: %w", err)
	}
	return nil
}

func validateParentRaw(raw []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	if err := CheckRequiredKeys(top["parent"], []string{"kind", "number", "id"}, []string{"kind", "number", "id"}); err != nil {
		return fmt.Errorf("parent: %w", err)
	}
	return nil
}

func typeForPath(p string) (reflect.Type, bool) {
	parsed, err := ClassifyPath(p)
	if err != nil {
		return nil, false
	}
	switch parsed.Category {
	case PathManifest:
		return reflect.TypeOf(Manifest{}), true
	case PathLabel:
		return reflect.TypeOf(Label{}), true
	case PathMilestone:
		return reflect.TypeOf(Milestone{}), true
	case PathIssueRecord:
		return reflect.TypeOf(Issue{}), true
	case PathPullRecord:
		return reflect.TypeOf(PullRequest{}), true
	case PathIssueComment, PathPullComment:
		return reflect.TypeOf(IssueComment{}), true
	case PathPullReview:
		return reflect.TypeOf(Review{}), true
	case PathPullReviewComment:
		return reflect.TypeOf(ReviewComment{}), true
	default:
		return nil, false
	}
}
