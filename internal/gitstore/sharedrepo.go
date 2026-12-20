package gitstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var (
	ErrSharedRepositoryNotAcknowledged = errors.New("shared Jujutsu repository risk requires acknowledgment for the selected ref")
	ErrSharedRepositoryChanged         = errors.New("shared repository markers changed during publication")
)

// SharedRepositoryMarker describes a Jujutsu marker found at a worktree root.
type SharedRepositoryMarker struct {
	Worktree string `json:"worktree"`
	Path     string `json:"path"`
	Kind     string `json:"kind"` // shared, ambiguous, foreign
	Detail   string `json:"detail"`
}

// SharedRepositoryPeer is a cached remote-tracking archive ref for the selected branch.
type SharedRepositoryPeer struct {
	Ref string `json:"ref"`
	OID string `json:"oid"`
}

// SharedRepositoryReport is an offline assessment of Jujutsu sharing risk for one selected ref.
type SharedRepositoryReport struct {
	SelectedRef            string                   `json:"selected_ref"`
	TipOID                 string                   `json:"tip_oid,omitempty"`
	TipPresent             bool                     `json:"tip_present"`
	CachedPeers            []SharedRepositoryPeer   `json:"cached_peers,omitempty"`
	Markers                []SharedRepositoryMarker `json:"markers,omitempty"`
	Uncertainty            []string                 `json:"uncertainty,omitempty"`
	Limitations            []string                 `json:"limitations,omitempty"`
	Exposure               string                   `json:"exposure"` // shared, unknown, none_detected
	RequiresAcknowledgment bool                     `json:"requires_acknowledgment"`
	State                  string                   `json:"state"`
}

const maxMarkerFileBytes = 4096

// AssessSharedRepository inspects worktree roots and linked worktrees for Jujutsu markers
// without invoking jj or modifying repository state. Missing markers never prove isolation.
func (s *Store) AssessSharedRepository(ctx context.Context, selectedRef string) (*SharedRepositoryReport, error) {
	if selectedRef == "" {
		selectedRef = s.ArchiveRef()
	}
	rep := &SharedRepositoryReport{
		SelectedRef: selectedRef,
		Limitations: []string{
			"Separate Jujutsu workspaces can share this Git repository without a .jj marker at any Git worktree root; absent markers do not prove isolation.",
		},
	}

	oid, exists, err := s.ResolveRefStrict(ctx, selectedRef)
	if err != nil {
		return nil, err
	}
	rep.TipOID = oid
	rep.TipPresent = exists

	peers, err := s.cachedArchivePeers(ctx, selectedRef)
	if err != nil {
		return nil, err
	}
	rep.CachedPeers = peers

	wts, err := s.ListWorktrees(ctx)
	if err != nil {
		return nil, err
	}
	seenRoots := map[string]bool{}
	roots := make([]string, 0, len(wts))
	for _, wt := range wts {
		if wt.Bare || wt.Path == "" || seenRoots[wt.Path] {
			continue
		}
		seenRoots[wt.Path] = true
		roots = append(roots, wt.Path)
	}
	if len(roots) == 0 && !s.IsBare {
		roots = append(roots, s.RepoDir)
	}
	sort.Strings(roots)

	for _, root := range roots {
		if _, statErr := os.Stat(root); statErr != nil {
			rep.Uncertainty = append(rep.Uncertainty, fmt.Sprintf("worktree %s is inaccessible: %v; cannot inspect .jj marker", root, statErr))
			continue
		}
		marker, uncertainty := s.inspectJujutsuMarker(root)
		if uncertainty != "" {
			rep.Uncertainty = append(rep.Uncertainty, uncertainty)
		}
		if marker != nil {
			rep.Markers = append(rep.Markers, *marker)
		}
	}
	sort.Slice(rep.Markers, func(i, j int) bool {
		if rep.Markers[i].Worktree != rep.Markers[j].Worktree {
			return rep.Markers[i].Worktree < rep.Markers[j].Worktree
		}
		return rep.Markers[i].Path < rep.Markers[j].Path
	})
	sort.Strings(rep.Uncertainty)

	shared := false
	ambiguous := false
	for _, marker := range rep.Markers {
		switch marker.Kind {
		case "shared":
			shared = true
		case "ambiguous":
			ambiguous = true
		}
	}
	rep.RequiresAcknowledgment = shared || ambiguous || len(rep.Uncertainty) > 0
	switch {
	case shared:
		rep.Exposure = "shared"
	case rep.RequiresAcknowledgment:
		rep.Exposure = "unknown"
	default:
		rep.Exposure = "none_detected"
	}
	state, err := sharedRepositoryState(rep)
	if err != nil {
		return nil, err
	}
	rep.State = state
	return rep, nil
}

func (s *Store) cachedArchivePeers(ctx context.Context, selectedRef string) ([]SharedRepositoryPeer, error) {
	remotesOut, err := s.run(ctx, nil, nil, "remote")
	if err != nil {
		return nil, err
	}
	remotes := strings.Fields(string(remotesOut))
	branch := archiveStatusBranch(selectedRef, remotes)
	if branch == "" {
		branch = s.archiveBranch
	}
	out, err := s.run(ctx, nil, nil, "for-each-ref", "--format=%(refname)%09%(objectname)", "refs/remotes")
	if err != nil {
		return nil, err
	}
	peersByRef := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		ref, oid, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "\t")
		if !ok || ref == "" {
			continue
		}
		if archiveStatusBranch(ref, remotes) == branch {
			peersByRef[ref] = oid
		}
	}
	// Cached tracking refs can also include configured remotes whose refs were not enumerated.
	for _, remote := range remotes {
		ref := trackingStatusPrefix + remote + "/" + branch
		if _, ok := peersByRef[ref]; !ok {
			if oid, exists, resolveErr := s.ResolveRefStrict(ctx, ref); resolveErr == nil && exists {
				peersByRef[ref] = oid
			}
		}
	}
	peers := make([]SharedRepositoryPeer, 0, len(peersByRef))
	for ref, oid := range peersByRef {
		peers = append(peers, SharedRepositoryPeer{Ref: ref, OID: oid})
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].Ref < peers[j].Ref })
	return peers, nil
}

func (s *Store) inspectJujutsuMarker(root string) (*SharedRepositoryMarker, string) {
	jjPath := filepath.Join(root, ".jj")
	info, err := os.Lstat(jjPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ""
		}
		return nil, fmt.Sprintf("worktree %s: cannot inspect .jj marker: %v", root, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, readErr := os.Readlink(jjPath)
		detail := "is a symbolic link"
		if readErr == nil {
			detail = "is a symbolic link to " + target
		}
		return &SharedRepositoryMarker{Worktree: root, Path: jjPath, Kind: "ambiguous", Detail: ".jj " + detail}, ""
	}
	if !info.IsDir() {
		return &SharedRepositoryMarker{Worktree: root, Path: jjPath, Kind: "ambiguous", Detail: ".jj is not a directory"}, ""
	}

	storeDir := filepath.Join(jjPath, "repo", "store")
	targetPath := filepath.Join(storeDir, "git_target")
	raw, readErr := readBoundedFile(targetPath, maxMarkerFileBytes)
	if readErr != nil {
		detail := "cannot read .jj/repo/store/git_target: " + readErr.Error()
		if os.IsNotExist(readErr) {
			detail = ".jj/repo/store/git_target is missing (internal Git store or incomplete marker)"
		}
		return &SharedRepositoryMarker{Worktree: root, Path: jjPath, Kind: "ambiguous", Detail: detail}, ""
	}
	target := strings.TrimSpace(string(raw))
	if target == "" {
		return &SharedRepositoryMarker{Worktree: root, Path: targetPath, Kind: "ambiguous", Detail: "git_target is empty"}, ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(storeDir, target)
	}
	resolved, ok := resolveGitDirTarget(target)
	if !ok {
		return &SharedRepositoryMarker{Worktree: root, Path: targetPath, Kind: "ambiguous", Detail: "git_target points to missing or unresolvable path " + target}, ""
	}
	common, owned := gitCommonDir(resolved)
	if !owned {
		return &SharedRepositoryMarker{Worktree: root, Path: targetPath, Kind: "ambiguous", Detail: "git_target points to " + resolved + " whose owning common directory cannot be resolved"}, ""
	}
	if samePath(common, s.CommonDir) || samePath(resolved, s.CommonDir) || samePath(resolved, s.GitDir) {
		return &SharedRepositoryMarker{Worktree: root, Path: targetPath, Kind: "shared", Detail: "git_target points to this repository (" + resolved + ")"}, ""
	}
	return &SharedRepositoryMarker{Worktree: root, Path: targetPath, Kind: "foreign", Detail: "git_target points to a different existing repository (" + resolved + "); stale marker for this Git repository"}, ""
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	buf := make([]byte, limit+1)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return nil, err
	}
	if int64(n) > limit {
		return nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	return buf[:n], nil
}

func resolveGitDirTarget(target string) (string, bool) {
	info, err := os.Stat(target)
	if err != nil {
		return "", false
	}
	if info.IsDir() {
		resolved, err := filepath.EvalSymlinks(target)
		if err != nil {
			return "", false
		}
		return filepath.Clean(resolved), true
	}
	if info.Mode().IsRegular() {
		raw, err := readBoundedFile(target, maxMarkerFileBytes)
		if err != nil {
			return "", false
		}
		line := strings.TrimSpace(string(raw))
		rest, ok := strings.CutPrefix(line, "gitdir:")
		if !ok {
			return "", false
		}
		dir := strings.TrimSpace(rest)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(target), dir)
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			return "", false
		}
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return "", false
		}
		return filepath.Clean(resolved), true
	}
	return "", false
}

// gitCommonDir resolves a Git directory to its common directory. A linked-worktree
// administrative directory carries a commondir file; a standalone Git directory is its own
// common directory. ok=false means ownership cannot be established.
func gitCommonDir(dir string) (string, bool) {
	raw, err := readBoundedFile(filepath.Join(dir, "commondir"), maxMarkerFileBytes)
	if err != nil {
		if os.IsNotExist(err) && filepath.Base(filepath.Dir(dir)) != "worktrees" {
			return dir, true
		}
		return "", false
	}
	target := strings.TrimSpace(string(raw))
	if target == "" {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", false
	}
	return filepath.Clean(resolved), true
}

func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && filepath.Clean(ra) == filepath.Clean(rb)
}

func sharedRepositoryState(rep *SharedRepositoryReport) (string, error) {
	clone := *rep
	clone.State = ""
	// Archive tip movement is guarded separately by ExpectedParentOID and ref transactions.
	clone.TipOID = ""
	clone.TipPresent = false
	raw, err := json.Marshal(clone)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// CheckSharedRepository assesses the selected ref and enforces scoped acknowledgment and
// expected-state preconditions without writing anything. It is used before network collection.
func (s *Store) CheckSharedRepository(ctx context.Context, ref, expectedState, acknowledgeRef string) (*SharedRepositoryReport, error) {
	return s.checkSharedRepository(ctx, ref, PublishOptions{
		ExpectedSharedRepositoryState:  expectedState,
		AcknowledgeSharedRepositoryRef: acknowledgeRef,
	})
}

// checkSharedRepository enforces the scoped acknowledgment and expected-state contract.
func (s *Store) checkSharedRepository(ctx context.Context, ref string, opts PublishOptions) (*SharedRepositoryReport, error) {
	report, err := s.AssessSharedRepository(ctx, ref)
	if err != nil {
		return nil, err
	}
	if opts.ExpectedSharedRepositoryState != "" && opts.ExpectedSharedRepositoryState != report.State {
		return report, fmt.Errorf("%w: repository sharing state changed during collection (expected %s, got %s)", ErrSharedRepositoryChanged, opts.ExpectedSharedRepositoryState, report.State)
	}
	if opts.AcknowledgeSharedRepositoryRef != "" && opts.AcknowledgeSharedRepositoryRef != ref {
		return report, fmt.Errorf("%w: acknowledgment names %s but selected ref is %s", ErrSharedRepositoryNotAcknowledged, opts.AcknowledgeSharedRepositoryRef, ref)
	}
	if report.RequiresAcknowledgment && opts.AcknowledgeSharedRepositoryRef != ref {
		return report, fmt.Errorf("%w: %s exposure=%s (pass --acknowledge-shared-repo-risk %s after reviewing the marker report)", ErrSharedRepositoryNotAcknowledged, ref, report.Exposure, ref)
	}
	return report, nil
}
