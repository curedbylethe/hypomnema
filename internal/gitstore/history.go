package gitstore

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// SnapshotPair contains two validated snapshots from a single pinned archive
// history. Before is nil and BeforeOID is empty for a default comparison at root.
type SnapshotPair struct {
	Ref, BeforeOID, AfterOID string
	Before, After            *archive.Snapshot
}

// LoadSnapshotPair compares the selected tip with its parent by default. Two
// explicit revisions select endpoints in argument order, regardless of age.
func (s *Store) LoadSnapshotPair(ctx context.Context, refOverride string, revisions []string) (*SnapshotPair, error) {
	if len(revisions) != 0 && len(revisions) != 2 {
		return nil, fmt.Errorf("%w: expected zero or two archive revisions", ErrInvalidArchive)
	}
	if refOverride != "" {
		if !strings.HasPrefix(refOverride, "refs/") {
			return nil, fmt.Errorf("%w: expected a full archive ref, got %q", ErrInvalidArchive, refOverride)
		}
		if _, err := s.run(ctx, nil, nil, "check-ref-format", refOverride); err != nil {
			return nil, fmt.Errorf("%w: invalid archive ref %q: %w", ErrInvalidArchive, refOverride, err)
		}
	}
	ref, tip, err := s.SelectArchiveRef(ctx, refOverride)
	if err != nil {
		return nil, err
	}
	if !utf8.ValidString(ref) {
		return nil, fmt.Errorf("%w: selected archive ref is not valid UTF-8", ErrInvalidArchive)
	}
	if tip == "" {
		return nil, fmt.Errorf("%w: archive ref %s not found", ErrInvalidArchive, ref)
	}
	chain, err := s.archiveHistory(ctx, tip)
	if err != nil {
		return nil, err
	}
	if chain[0].oid != tip {
		return nil, fmt.Errorf("%w: %s must point directly to a commit", ErrInvalidArchive, ref)
	}
	if err := s.checkSourceAncestry(ctx, tip, true); err != nil {
		return nil, err
	}
	root := chain[len(chain)-1]
	// rev-list hides a shallow boundary's parents. Inspect the actual commit
	// header so a shallow source checkout can still hold a complete archive.
	raw, err := s.run(ctx, nil, nil, "cat-file", "commit", root.oid)
	if err != nil {
		return nil, classifyMissingOrError(err)
	}
	header, _, ok := bytes.Cut(raw, []byte("\n\n"))
	if !ok || bytes.Contains(header, []byte("\nparent ")) {
		return nil, fmt.Errorf("%w: archive history is shallow or incomplete at %s", ErrInvalidArchive, root.oid)
	}

	var before archiveCommit
	after := chain[0]
	if len(revisions) == 2 {
		before, err = s.archiveRevision(ctx, ref, chain, revisions[0])
		if err != nil {
			return nil, err
		}
		after, err = s.archiveRevision(ctx, ref, chain, revisions[1])
		if err != nil {
			return nil, err
		}
	} else if len(chain) > 1 {
		before = chain[1]
	}

	pair := &SnapshotPair{Ref: ref, BeforeOID: before.oid, AfterOID: after.oid}
	pair.After, err = s.readSnapshot(ctx, after.oid)
	if err != nil {
		return nil, fmt.Errorf("%w: commit %s: %w", ErrInvalidArchive, after.oid, err)
	}
	origin := pair.After.Manifest.Origin
	if before.tree == after.tree {
		pair.Before = pair.After
	} else if before.oid != "" {
		pair.Before, err = s.readSnapshot(ctx, before.oid)
		if err != nil {
			return nil, fmt.Errorf("%w: commit %s: %w", ErrInvalidArchive, before.oid, err)
		}
		if err := checkOriginIdentity(origin, pair.Before.Manifest.Origin); err != nil {
			return nil, err
		}
	}

	// Bind interior endpoints to both ends of the selected history without
	// loading extra snapshots or reading an endpoint's manifest twice.
	for _, bound := range []archiveCommit{root, chain[0]} {
		if bound.tree == before.tree || bound.tree == after.tree {
			continue
		}
		m, err := s.ReadManifest(ctx, bound.oid)
		if err != nil {
			return nil, fmt.Errorf("%w: commit %s: %w", ErrInvalidArchive, bound.oid, err)
		}
		if err := archive.ValidateManifest(m); err != nil {
			return nil, fmt.Errorf("%w: commit %s: %w", ErrInvalidArchive, bound.oid, err)
		}
		if err := checkOriginIdentity(origin, m.Origin); err != nil {
			return nil, err
		}
	}
	return pair, nil
}

var archiveOIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)

// archiveRevision never passes a revision expression to Git. Resolve the base
// on the selected chain first, then walk back by the requested parent count.
func (s *Store) archiveRevision(ctx context.Context, ref string, chain []archiveCommit, rev string) (archiveCommit, error) {
	base, parent := strings.CutSuffix(rev, "^")
	distance := 0
	if parent {
		distance = 1
	} else if name, n, ok := strings.Cut(rev, "~"); ok {
		offset, err := strconv.ParseUint(n, 10, 64)
		if err != nil || offset >= uint64(len(chain)) {
			return archiveCommit{}, fmt.Errorf("%w: invalid ancestor %q", ErrInvalidArchive, rev)
		}
		base, distance = name, int(offset)
	}

	switch {
	// A hexadecimal short branch name must never shadow a commit ID.
	case archiveOIDPattern.MatchString(base):
		base = strings.ToLower(base)
		if len(base) < len(chain[0].oid) {
			out, err := s.run(ctx, nil, nil, "rev-parse", "--disambiguate="+base)
			if err != nil {
				return archiveCommit{}, err
			}
			matches := strings.Fields(string(out))
			if len(matches) != 1 {
				return archiveCommit{}, fmt.Errorf("%w: missing or ambiguous object ID %q", ErrInvalidArchive, base)
			}
			base = matches[0]
		}
	case base == ref, base == strings.TrimPrefix(ref, localStatusPrefix), base == strings.TrimPrefix(ref, trackingStatusPrefix):
		base = chain[0].oid
	default:
		return archiveCommit{}, fmt.Errorf("%w: invalid archive revision %q", ErrInvalidArchive, rev)
	}
	for i, commit := range chain {
		if commit.oid == base && i+distance < len(chain) {
			return chain[i+distance], nil
		}
	}
	return archiveCommit{}, fmt.Errorf("%w: revision %q is outside the history of %s", ErrInvalidArchive, rev, ref)
}
