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
// unknown additive top-level fields from any retained manifest or canonical record file.
func CheckTreeAdditivePreservation(oldFiles, newFiles map[string][]byte) error {
	for p, oldRaw := range oldFiles {
		newRaw, ok := newFiles[p]
		if !ok {
			continue
		}
		known, ok := knownKeysForPath(p)
		if !ok {
			continue
		}
		if err := CheckAdditivePreservation(oldRaw, newRaw, known); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

func knownKeysForPath(p string) (map[string]bool, bool) {
	parsed, err := ClassifyPath(p)
	if err != nil {
		return nil, false
	}
	switch parsed.Category {
	case PathManifest:
		return KnownStructJSONKeys(reflect.TypeOf(Manifest{})), true
	case PathLabel:
		return KnownStructJSONKeys(reflect.TypeOf(Label{})), true
	case PathMilestone:
		return KnownStructJSONKeys(reflect.TypeOf(Milestone{})), true
	case PathIssueRecord:
		return KnownStructJSONKeys(reflect.TypeOf(Issue{})), true
	case PathPullRecord:
		return KnownStructJSONKeys(reflect.TypeOf(PullRequest{})), true
	case PathIssueComment, PathPullComment:
		return KnownStructJSONKeys(reflect.TypeOf(IssueComment{})), true
	case PathPullReview:
		return KnownStructJSONKeys(reflect.TypeOf(Review{})), true
	case PathPullReviewComment:
		return KnownStructJSONKeys(reflect.TypeOf(ReviewComment{})), true
	default:
		return nil, false
	}
}
