package gitstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// Sentinel errors for M1 branch ownership, safety, concurrency, and portability guards.
var (
	ErrSymbolicRef               = errors.New("archive ref is a symbolic ref")
	ErrBranchCheckedOut          = errors.New("archive branch is checked out or targeted by HEAD")
	ErrUnrelatedBranch           = errors.New("existing archive ref does not belong to Hypomnema")
	ErrOriginMismatch            = errors.New("archive origin mismatch")
	ErrReauthorizationRequired   = errors.New("origin owner or visibility changed; explicit reauthorization required")
	ErrDivergedHistory           = errors.New("local and remote archive histories diverged")
	ErrLocalBehindRemote         = errors.New("local archive branch is behind remote-tracking archive")
	ErrConcurrentModification    = errors.New("archive ref modified concurrently")
	ErrLockContention            = errors.New("archive ref lock contention")
	ErrHookRejected              = errors.New("reference-transaction hook rejected archive update")
	ErrDisclosureNotAcknowledged = errors.New("initial archive write requires disclosure acknowledgment")
	ErrMissingObjects            = errors.New("missing Git objects in archive history")
	ErrInvalidArchive            = errors.New("invalid archive tree or history")
)

// WorktreeInfo describes one worktree reported by `git worktree list --porcelain -z`.
type WorktreeInfo struct {
	Path   string
	Branch string
	Bare   bool
}

// RemoteArchiveCandidate describes a discovered tracking tip for the selected archive branch.
type RemoteArchiveCandidate struct {
	Ref    string
	OID    string
	Origin archive.Origin
}

// ListWorktrees returns all worktrees attached to the repository.
func (s *Store) ListWorktrees(ctx context.Context) ([]WorktreeInfo, error) {
	out, err := s.run(ctx, nil, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var list []WorktreeInfo
	var cur WorktreeInfo
	inBlock := false
	for _, field := range bytes.Split(out, []byte{0}) {
		if len(field) == 0 {
			if inBlock {
				list = append(list, cur)
				cur = WorktreeInfo{}
				inBlock = false
			}
			continue
		}
		inBlock = true
		line := string(field)
		switch {
		case strings.HasPrefix(line, "worktree "):
			cur.Path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(line, "branch ")
		case line == "bare":
			cur.Bare = true
		}
	}
	if inBlock {
		list = append(list, cur)
	}
	return list, nil
}

// CheckBranchOwnership verifies the selected archive ref is not symbolic, has no namespace
// collision, and is not checked out or targeted by an unborn HEAD in the main repo or any worktree.
func (s *Store) CheckBranchOwnership(ctx context.Context) error {
	ref := s.ArchiveRef()
	isSym, target, err := s.directSymbolicRef(ctx, ref)
	if err != nil {
		return err
	}
	if isSym {
		return fmt.Errorf("%w: %s -> %s", ErrSymbolicRef, ref, target)
	}

	// Reject refs below the selected branch name.
	coll, err := s.run(ctx, nil, nil, "for-each-ref", "--format=%(refname)", ref+"/")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(coll)) != "" {
		return fmt.Errorf("%w: conflicting namespace refs under %s/", ErrUnrelatedBranch, ref)
	}

	// Check both CommonDir HEAD (bare/main repo) and GitDir HEAD (linked worktree unborn HEAD).
	if sym, headTarget, err := s.IsSymbolicRef(ctx, "HEAD"); err != nil {
		return err
	} else if sym && headTarget == ref {
		return fmt.Errorf("%w: repository HEAD targets %s", ErrBranchCheckedOut, ref)
	}
	if s.GitDir != s.CommonDir {
		out, wtErr := s.runWithWorktree(ctx, s.GitDir, "symbolic-ref", "-q", "HEAD")
		if wtErr == nil {
			if strings.TrimSpace(string(out)) == ref {
				return fmt.Errorf("%w: worktree HEAD targets %s", ErrBranchCheckedOut, ref)
			}
		} else {
			var exitErr *exec.ExitError
			if !(errors.As(wtErr, &exitErr) && exitErr.ExitCode() == 1) {
				return fmt.Errorf("check worktree HEAD: %w", wtErr)
			}
		}
	}

	// Inspect every linked worktree via porcelain output and per-worktree HEAD lookup.
	wts, err := s.ListWorktrees(ctx)
	if err != nil {
		return err
	}
	for _, wt := range wts {
		if wt.Branch == ref {
			return fmt.Errorf("%w: worktree %s has %s checked out", ErrBranchCheckedOut, wt.Path, ref)
		}
		if wt.Path == "" {
			continue
		}
		// Double-check unborn HEAD inside linked worktree when porcelain omits branch.
		out, wtErr := s.runInRepo(ctx, "-C", wt.Path, "symbolic-ref", "-q", "HEAD")
		if wtErr == nil {
			if strings.TrimSpace(string(out)) == ref {
				return fmt.Errorf("%w: worktree %s HEAD targets %s", ErrBranchCheckedOut, wt.Path, ref)
			}
		} else {
			var exitErr *exec.ExitError
			if !(errors.As(wtErr, &exitErr) && exitErr.ExitCode() == 1) {
				return fmt.Errorf("check worktree %s HEAD: %w", wt.Path, wtErr)
			}
		}
	}
	return nil
}

// VerifyAncestryChain checks that tipOID is a valid single-parent linear archive chain whose
// orphan root has 0 parents, contains manifest.json, and shares no ancestry with source HEAD.
func (s *Store) VerifyAncestryChain(ctx context.Context, tipOID string) (rootOID string, commitCount int, err error) {
	return s.verifyAncestryChain(ctx, tipOID, false)
}

func (s *Store) verifyAncestryChain(ctx context.Context, tipOID string, allowNamedHead bool) (rootOID string, commitCount int, err error) {
	chain, err := s.archiveHistory(ctx, tipOID)
	if err != nil {
		return "", 0, err
	}
	rootOID = chain[len(chain)-1].oid
	// Confirm both root and tip carry manifest.json with format_version 1.
	for label, oid := range map[string]string{"root": rootOID, "tip": tipOID} {
		if _, err := s.ReadManifest(ctx, oid); err != nil {
			return "", 0, fmt.Errorf("%w: %s commit %s lacks valid manifest: %v", ErrUnrelatedBranch, label, oid, err)
		}
	}
	if err := s.checkSourceAncestry(ctx, tipOID, allowNamedHead); err != nil {
		return "", 0, err
	}
	return rootOID, len(chain), nil
}

type archiveCommit struct {
	oid, tree string
}

// archiveHistory returns a single chain from the pinned tip to its orphan root.
// Include each tree ID so equal trees can share a single validated snapshot.
func (s *Store) archiveHistory(ctx context.Context, tipOID string) ([]archiveCommit, error) {
	out, err := s.run(ctx, nil, nil, "rev-list", "--no-commit-header", "--format=%H %T %P", tipOID, "--")
	if err != nil {
		return nil, classifyMissingOrError(err)
	}
	var chain []archiveCommit
	var next string
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || len(fields) > 3 || (len(chain) > 0 && fields[0] != next) {
			return nil, fmt.Errorf("%w: expected a linear single-parent chain from %s", ErrUnrelatedBranch, tipOID)
		}
		chain = append(chain, archiveCommit{oid: fields[0], tree: fields[1]})
		next = ""
		if len(fields) == 3 {
			next = fields[2]
		}
	}
	if len(chain) == 0 || next != "" {
		return nil, fmt.Errorf("%w: missing or incomplete commit history for %s", ErrUnrelatedBranch, tipOID)
	}
	return chain, nil
}

func (s *Store) checkSourceAncestry(ctx context.Context, tipOID string, allowNamedHead bool) error {
	// Ensure archive history does not share ancestry with source HEAD (if HEAD resolves to a commit
	// and is not itself the archive branch, which allows read-only Verify on archive-only checkouts).
	headIsArchive := false
	if sym, target, symErr := s.IsSymbolicRef(ctx, "HEAD"); symErr == nil && sym {
		headIsArchive = target == archive.ArchiveRef && s.ArchiveRef() == archive.ArchiveRef
		if allowNamedHead && !headIsArchive && isArchiveStatusBranch(archiveStatusBranch(target, nil)) {
			m, err := s.ReadManifest(ctx, "HEAD")
			headIsArchive = err == nil && archive.ValidateManifest(m) == nil
		}
	}
	if !headIsArchive {
		if headOID, err := s.resolveCommitOID(ctx, "HEAD"); err == nil && headOID != "" {
			if headOID == tipOID {
				return fmt.Errorf("%w: archive tip equals source HEAD %s", ErrUnrelatedBranch, headOID)
			}
			mbOut, mbErr := s.run(ctx, nil, nil, "merge-base", tipOID, headOID)
			if mbErr == nil && strings.TrimSpace(string(mbOut)) != "" {
				return fmt.Errorf("%w: archive shares ancestry with source HEAD at %s", ErrUnrelatedBranch, strings.TrimSpace(string(mbOut)))
			}
			var exitErr *exec.ExitError
			if mbErr != nil && !(errors.As(mbErr, &exitErr) && exitErr.ExitCode() == 1) {
				return mbErr
			}
		}
	}
	return nil
}

func (s *Store) resolveCommitOID(ctx context.Context, rev string) (string, error) {
	out, err := s.run(ctx, nil, nil, "rev-parse", "--verify", "-q", rev+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// ReadManifest loads and strictly validates manifest.json from a commit or tree-ish.
func (s *Store) ReadManifest(ctx context.Context, rev string) (*archive.Manifest, error) {
	raw, err := s.run(ctx, nil, nil, "cat-file", "-p", rev+":"+archive.ManifestPath)
	if err != nil {
		return nil, classifyMissingOrError(err)
	}
	var m archive.Manifest
	extra, err := archive.DecodeStrict(raw, &m)
	if err != nil {
		return nil, err
	}
	m.Extra = extra
	if m.FormatVersion != archive.FormatVersion {
		return nil, fmt.Errorf("%w: %s has format_version %d", archive.ErrUnsupportedVersion, rev, m.FormatVersion)
	}
	return &m, nil
}

// IsAncestor returns true if ancestor is an ancestor of (or equal to) descendant.
func (s *Store) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	_, err := s.run(ctx, nil, nil, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// DiscoverRemoteArchives validates cached tracking refs for the selected branch.
func (s *Store) DiscoverRemoteArchives(ctx context.Context) ([]RemoteArchiveCandidate, error) {
	remotesOut, err := s.run(ctx, nil, nil, "remote")
	if err != nil {
		return nil, err
	}
	tips, err := s.trackingRefTips(ctx, strings.Fields(string(remotesOut)), s.archiveBranch)
	if err != nil {
		return nil, err
	}

	var candidates []RemoteArchiveCandidate
	for _, tip := range tips {
		if tip.oid == "" {
			continue
		}
		if _, _, err := s.VerifyAncestryChain(ctx, tip.oid); err != nil {
			return nil, fmt.Errorf("remote archive %s invalid: %w", tip.ref, err)
		}
		m, err := s.ReadManifest(ctx, tip.oid)
		if err != nil {
			return nil, err
		}
		if err := archive.ValidateManifest(m); err != nil {
			return nil, fmt.Errorf("remote archive %s invalid: %w", tip.ref, err)
		}
		candidates = append(candidates, RemoteArchiveCandidate{Ref: tip.ref, OID: tip.oid, Origin: m.Origin})
	}
	return candidates, nil
}

type trackingRefTip struct {
	ref string
	oid string
}

// trackingRefTips returns sorted cached tracking refs for branch and rejects symbolic refs.
// Enumeration omits dangling symbolic refs, so exact refs for configured remotes are probed too.
func (s *Store) trackingRefTips(ctx context.Context, remotes []string, branch string) ([]trackingRefTip, error) {
	out, err := s.run(ctx, nil, nil, "for-each-ref", "--format=%(refname)%09%(objectname)", "refs/remotes")
	if err != nil {
		return nil, err
	}
	tips := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		ref, oid, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "\t")
		if ok && archiveStatusBranch(ref, remotes) == branch {
			tips[ref] = oid
		}
	}
	for _, remote := range remotes {
		ref := trackingStatusPrefix + remote + "/" + branch
		if _, ok := tips[ref]; !ok {
			tips[ref] = ""
		}
	}
	refs := make([]string, 0, len(tips))
	for ref := range tips {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	result := make([]trackingRefTip, 0, len(refs))
	for _, ref := range refs {
		if symbolic, target, err := s.directSymbolicRef(ctx, ref); err != nil {
			return nil, err
		} else if symbolic {
			return nil, fmt.Errorf("%w: remote-tracking ref %s -> %s is symbolic", ErrSymbolicRef, ref, target)
		}
		result = append(result, trackingRefTip{ref: ref, oid: tips[ref]})
	}
	return result, nil
}

func checkOriginIdentity(existing, candidate archive.Origin) error {
	if existing.Provider != candidate.Provider || existing.Instance != candidate.Instance {
		return fmt.Errorf("%w: provider/instance %s/%s != %s/%s",
			ErrOriginMismatch, existing.Provider, existing.Instance, candidate.Provider, candidate.Instance)
	}
	if existing.RepositoryID != candidate.RepositoryID {
		return fmt.Errorf("%w: repository_id %s != %s (slug %s -> %s)",
			ErrOriginMismatch, existing.RepositoryID, candidate.RepositoryID, existing.Slug, candidate.Slug)
	}
	return nil
}

// CheckOriginCompatibility enforces repository identity binding across archive commits.
func CheckOriginCompatibility(existing, candidate archive.Origin, allowOwnerOrVisChange bool) error {
	if err := checkOriginIdentity(existing, candidate); err != nil {
		return err
	}
	if existing.OwnerID != candidate.OwnerID && !allowOwnerOrVisChange {
		return fmt.Errorf("%w: owner_id changed from %s to %s",
			ErrReauthorizationRequired, existing.OwnerID, candidate.OwnerID)
	}
	if existing.Visibility != candidate.Visibility && !allowOwnerOrVisChange {
		return fmt.Errorf("%w: visibility changed from %s to %s",
			ErrReauthorizationRequired, existing.Visibility, candidate.Visibility)
	}
	if existing.Slug != candidate.Slug {
		foundAlias := false
		for _, a := range candidate.Aliases {
			if a == existing.Slug {
				foundAlias = true
				break
			}
		}
		if !foundAlias {
			return fmt.Errorf("%w: slug changed from %s to %s without recording prior slug in aliases",
				ErrOriginMismatch, existing.Slug, candidate.Slug)
		}
	}
	return nil
}

func classifyMissingOrError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "missing") || strings.Contains(msg, "bad object") || strings.Contains(msg, "not a valid object") {
		return fmt.Errorf("%w: %v", ErrMissingObjects, err)
	}
	return err
}
