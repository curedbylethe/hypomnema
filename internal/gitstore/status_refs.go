package gitstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// ArchiveInventory reports observations from local refs and cached remote-tracking refs.
type ArchiveInventory struct {
	RemoteFreshness string             `json:"remote_freshness"`
	Archives        []ArchiveRefStatus `json:"archives"`
}

// ArchiveRefStatus describes one ref and its relationship to copies of the same archive.
type ArchiveRefStatus struct {
	Ref              string                            `json:"ref"`
	OID              string                            `json:"oid"`
	SyncState        string                            `json:"sync_state"`
	LocalTip         string                            `json:"local_tip,omitempty"`
	RemoteArchives   []RemoteArchiveCandidate          `json:"remote_archives,omitempty"`
	Origin           *archive.Origin                   `json:"origin,omitempty"`
	Run              *archive.RunWindow                `json:"run,omitempty"`
	Coverage         map[string]archive.FamilyCoverage `json:"coverage,omitempty"`
	Warnings         []string                          `json:"warnings,omitempty"`
	SharedRepository *SharedRepositoryReport           `json:"shared_repository,omitempty"`
}

type statusRef struct {
	ref      string
	oid      string
	branch   string
	tracking bool
	manifest *archive.Manifest
	err      error
}

const localStatusPrefix = "refs/heads/"
const trackingStatusPrefix = "refs/remotes/"

func archiveStatusBranch(ref string, remotes []string) string {
	if name, ok := strings.CutPrefix(ref, localStatusPrefix); ok {
		return name
	}
	if name, ok := strings.CutPrefix(ref, trackingStatusPrefix); ok {
		var remote string
		for _, candidate := range remotes {
			if len(candidate) > len(remote) && strings.HasPrefix(name, candidate+"/") {
				remote = candidate
			}
		}
		if remote != "" {
			return name[len(remote)+1:]
		}
		_, branch, _ := strings.Cut(name, "/")
		return branch
	}
	return ""
}

func isArchiveStatusBranch(branch string) bool {
	return branch == "forge-history" ||
		(strings.HasPrefix(branch, "forge-history-") && len(branch) > len("forge-history-") && !strings.Contains(branch, "/"))
}

func (s *Store) statusRefs(ctx context.Context, selected string) ([]statusRef, error) {
	out, err := s.run(ctx, nil, nil, "remote")
	if err != nil {
		return nil, err
	}
	var remotes []string
	if len(out) > 0 {
		remotes = strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
		for i := range remotes {
			remotes[i] = strings.TrimSuffix(remotes[i], "\r")
		}
	}
	branch := archiveStatusBranch(selected, remotes)
	out, err = s.run(ctx, nil, nil, "for-each-ref",
		"--format=%(refname)%09%(objectname)%09%(symref)", "refs/heads", "refs/remotes")
	if err != nil {
		return nil, err
	}
	var refs []statusRef
	seen := make(map[string]bool)
	branches := make(map[string]bool)
	if branch == "" {
		branches["forge-history"] = true
	} else {
		branches[branch] = true
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSuffix(line, "\r")
		ref, rest, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		name := archiveStatusBranch(ref, remotes)
		if (branch != "" && name != branch) || (branch == "" && !isArchiveStatusBranch(name)) {
			continue
		}
		oid, sym, _ := strings.Cut(rest, "\t")
		entry := statusRef{ref: ref, oid: oid, branch: name, tracking: strings.HasPrefix(ref, trackingStatusPrefix)}
		if sym != "" {
			entry.err = fmt.Errorf("%w: %s -> %s", ErrSymbolicRef, ref, sym)
		} else {
			entry.manifest, entry.err = s.statusManifest(ctx, oid)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		refs = append(refs, entry)
		seen[ref], branches[name] = true, true
	}

	// for-each-ref skips dangling symbolic refs. Probe known counterpart names.
	for name := range branches {
		candidates := []string{localStatusPrefix + name}
		for _, remote := range remotes {
			candidates = append(candidates, trackingStatusPrefix+remote+"/"+name)
		}
		for _, ref := range candidates {
			if seen[ref] {
				continue
			}
			symbolic, target, err := s.directSymbolicRef(ctx, ref)
			if err != nil {
				return nil, err
			}
			if symbolic {
				refs = append(refs, statusRef{ref: ref, branch: name, err: fmt.Errorf("%w: %s -> %s", ErrSymbolicRef, ref, target)})
			}
		}
	}
	slices.SortFunc(refs, func(a, b statusRef) int { return strings.Compare(a.ref, b.ref) })
	return refs, nil
}

func (s *Store) statusManifest(ctx context.Context, oid string) (*archive.Manifest, error) {
	m, err := s.ReadManifest(ctx, oid)
	if err != nil {
		return nil, err
	}
	if err := archive.ValidateManifest(m); err != nil {
		return nil, err
	}
	if _, _, err := s.verifyAncestryChain(ctx, oid, true); err != nil {
		return nil, err
	}
	return m, nil
}

func (s *Store) statusExplicit(ctx context.Context, rep *StatusReport, ref string) error {
	rep.TargetRef = ref
	branch := archiveStatusBranch(ref, nil)
	if branch != "" {
		refs, err := s.statusRefs(ctx, ref)
		if err != nil {
			return err
		}
		for _, selected := range refs {
			if selected.ref != ref {
				continue
			}
			if selected.err != nil {
				return fmt.Errorf("%w: %s: %w", ErrInvalidArchive, ref, selected.err)
			}
			rep.setManifest(selected.manifest)
			return s.setScopedTopology(ctx, rep, selected, refs)
		}
	}

	// Other explicitly named refs remain readable but have no local/tracking peers.
	_, oid, err := s.SelectArchiveRef(ctx, ref)
	if err != nil {
		return err
	}
	if branch != "" {
		return fmt.Errorf("%w: %s changed during status; retry", ErrConcurrentModification, ref)
	}
	m, err := s.statusManifest(ctx, oid)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInvalidArchive, ref, err)
	}
	rep.setManifest(m)
	rep.SyncState = "selected_ref"
	return nil
}

func (s *Store) setScopedTopology(ctx context.Context, rep *StatusReport, selected statusRef, refs []statusRef) error {
	origin := selected.manifest.Origin
	incomplete := false
	for _, entry := range refs {
		if entry.branch != selected.branch {
			continue
		}
		if entry.err != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("cannot compare %s: %v", entry.ref, entry.err))
			incomplete = true
			continue
		}
		peer := entry.manifest.Origin
		if peer.Provider != origin.Provider || peer.Instance != origin.Instance || peer.RepositoryID != origin.RepositoryID {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s has a different repository identity", entry.ref))
			continue
		}
		if entry.tracking {
			rep.RemoteArchives = append(rep.RemoteArchives, RemoteArchiveCandidate{Ref: entry.ref, OID: entry.oid, Origin: peer})
		} else {
			rep.HasLocal, rep.LocalTip = true, entry.oid
		}
	}
	if incomplete {
		rep.SyncState = "unknown"
		return nil
	}
	if err := s.setSyncState(ctx, rep); err != nil {
		return err
	}
	if rep.SyncState != "diverged" && len(rep.RemoteArchives) > 1 {
		if _, err := s.selectCompatibleRemoteTip(ctx, rep.RemoteArchives); errors.Is(err, ErrDivergedHistory) {
			rep.SyncState = "remotes_diverged"
			if rep.HasLocal {
				rep.SyncState = "diverged"
			}
		} else if err != nil {
			return err
		}
	}
	if rep.SyncState == "diverged" || rep.SyncState == "remotes_diverged" {
		rep.Warnings = append(rep.Warnings, "cached archive tips have diverged")
	}
	return nil
}

func (s *Store) setSyncState(ctx context.Context, rep *StatusReport) error {
	switch {
	case rep.HasLocal && len(rep.RemoteArchives) == 0:
		rep.SyncState = "local_only"
	case !rep.HasLocal && len(rep.RemoteArchives) == 1:
		rep.SyncState = "remote_only"
	case !rep.HasLocal && len(rep.RemoteArchives) > 1:
		rep.SyncState = "multiple_remotes"
	case !rep.HasLocal:
		rep.SyncState = "uninitialized"
	default:
		rep.SyncState = "in_sync"
		for _, remote := range rep.RemoteArchives {
			if remote.OID == rep.LocalTip {
				continue
			}
			behind, err := s.IsAncestor(ctx, rep.LocalTip, remote.OID)
			if err != nil {
				return err
			}
			if behind {
				rep.SyncState = "local_behind"
				continue
			}
			ahead, err := s.IsAncestor(ctx, remote.OID, rep.LocalTip)
			if err != nil {
				return err
			}
			if !ahead {
				rep.SyncState = "diverged"
				break
			}
			if rep.SyncState == "in_sync" {
				rep.SyncState = "local_ahead"
			}
		}
	}
	return nil
}

// StatusAll inventories the standard archive branch and named siblings without fetching.
func (s *Store) StatusAll(ctx context.Context) (*ArchiveInventory, error) {
	refs, err := s.statusRefs(ctx, "")
	if err != nil {
		return nil, err
	}
	inventory := &ArchiveInventory{RemoteFreshness: "unknown", Archives: make([]ArchiveRefStatus, 0, len(refs))}
	for _, selected := range refs {
		entry := ArchiveRefStatus{Ref: selected.ref, OID: selected.oid, SyncState: "invalid"}
		if shared, assessErr := s.AssessSharedRepository(ctx, selected.ref); assessErr == nil {
			entry.SharedRepository = shared
		}
		if selected.err != nil {
			entry.Warnings = []string{selected.err.Error()}
		} else {
			rep := &StatusReport{}
			if err := s.setScopedTopology(ctx, rep, selected, refs); err != nil {
				return nil, err
			}
			entry.SyncState, entry.LocalTip, entry.RemoteArchives = rep.SyncState, rep.LocalTip, rep.RemoteArchives
			entry.Origin = &selected.manifest.Origin
			entry.Run = &selected.manifest.Run
			entry.Coverage = selected.manifest.Coverage
			entry.Warnings = append(rep.Warnings, selected.manifest.Limitations...)
		}
		inventory.Archives = append(inventory.Archives, entry)
	}
	return inventory, nil
}
