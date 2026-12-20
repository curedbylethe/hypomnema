package gitstore

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// StatusReport reports offline archive state, coverage, unconfirmed records, hooks, and push risks.
type StatusReport struct {
	RepoDir             string                            `json:"repo_dir"`
	CommonDir           string                            `json:"common_dir"`
	TargetRef           string                            `json:"target_ref"`
	LocalTip            string                            `json:"local_tip,omitempty"`
	HasLocal            bool                              `json:"has_local"`
	RemoteArchives      []RemoteArchiveCandidate          `json:"remote_archives,omitempty"`
	SyncState           string                            `json:"sync_state"`
	Warnings            []string                          `json:"warnings,omitempty"`
	Origin              *archive.Origin                   `json:"origin,omitempty"`
	FormatVersion       int                               `json:"format_version,omitempty"`
	APIVersion          string                            `json:"api_version,omitempty"`
	Access              *archive.AccessContext            `json:"access,omitempty"`
	Run                 *archive.RunWindow                `json:"run,omitempty"`
	Coverage            map[string]archive.FamilyCoverage `json:"coverage,omitempty"`
	ExcludedFamilies    map[string]string                 `json:"excluded_families,omitempty"`
	Unconfirmed         []archive.UnconfirmedRecord       `json:"unconfirmed,omitempty"`
	UnconfirmedByReason map[string]int                    `json:"unconfirmed_by_reason,omitempty"`
	Limitations         []string                          `json:"limitations,omitempty"`
	ActiveHooks         []string                          `json:"active_hooks,omitempty"`
	PushRisks           []PushRisk                        `json:"push_risks,omitempty"`
	SharedRepository    *SharedRepositoryReport           `json:"shared_repository,omitempty"`
}

// VerifyReport separates cryptographic/structural integrity from coverage/completeness limits.
type VerifyReport struct {
	Ref               string   `json:"ref"`
	SyncState         string   `json:"sync_state,omitempty"`
	TipOID            string   `json:"tip_oid,omitempty"`
	RootOID           string   `json:"root_oid,omitempty"`
	CommitCount       int      `json:"commit_count"`
	IntegrityOK       bool     `json:"integrity_ok"`
	IntegrityErrors   []string `json:"integrity_errors,omitempty"`
	Shallow           bool     `json:"shallow"`
	PartialClone      bool     `json:"partial_clone"`
	HasAdditiveFields bool     `json:"has_additive_fields"`
	AdditiveFiles     []string `json:"additive_files,omitempty"`
	// Completeness / coverage details reported separately from integrity.
	Origin              *archive.Origin                   `json:"origin,omitempty"`
	APIVersion          string                            `json:"api_version,omitempty"`
	Access              *archive.AccessContext            `json:"access,omitempty"`
	Run                 *archive.RunWindow                `json:"run,omitempty"`
	RunMode             string                            `json:"run_mode,omitempty"`
	Coverage            map[string]archive.FamilyCoverage `json:"coverage,omitempty"`
	ExcludedFamilies    map[string]string                 `json:"excluded_families,omitempty"`
	UnconfirmedCount    int                               `json:"unconfirmed_count"`
	UnconfirmedByReason map[string]int                    `json:"unconfirmed_by_reason,omitempty"`
	Limitations         []string                          `json:"limitations,omitempty"`
}

func summarizeCoverageMeta(coverage map[string]archive.FamilyCoverage, unconfirmed []archive.UnconfirmedRecord) (excluded map[string]string, byReason map[string]int) {
	for fam, cov := range coverage {
		if cov.Mode == "excluded" {
			if excluded == nil {
				excluded = make(map[string]string)
			}
			reason := "excluded"
			if cov.ExclusionReason != nil && *cov.ExclusionReason != "" {
				reason = *cov.ExclusionReason
			}
			excluded[fam] = reason
		}
	}
	for _, u := range unconfirmed {
		if byReason == nil {
			byReason = make(map[string]int)
		}
		byReason[u.Reason]++
	}
	return excluded, byReason
}

// SelectArchiveRef resolves the ref to inspect: explicit refOverride if given, else the selected local
// archive branch or a compatible tip on the corresponding remote-tracking refs.
func (s *Store) SelectArchiveRef(ctx context.Context, refOverride string) (ref string, oid string, err error) {
	if refOverride != "" {
		if isSym, target, symErr := s.directSymbolicRef(ctx, refOverride); symErr != nil {
			return "", "", symErr
		} else if isSym {
			return "", "", fmt.Errorf("%w: %s -> %s", ErrSymbolicRef, refOverride, target)
		}
		id, ok, err := s.ResolveRefStrict(ctx, refOverride)
		if err != nil {
			return "", "", err
		}
		if !ok {
			return "", "", fmt.Errorf("%w: ref %s not found", ErrInvalidArchive, refOverride)
		}
		return refOverride, id, nil
	}

	if isSym, target, err := s.directSymbolicRef(ctx, s.ArchiveRef()); err != nil {
		return "", "", err
	} else if isSym {
		return "", "", fmt.Errorf("%w: %s -> %s", ErrSymbolicRef, s.ArchiveRef(), target)
	}
	if id, ok, err := s.ResolveRefStrict(ctx, s.ArchiveRef()); err != nil {
		return "", "", err
	} else if ok {
		return s.ArchiveRef(), id, nil
	}

	remotes, err := s.DiscoverRemoteArchives(ctx)
	if err != nil {
		return "", "", err
	}
	if len(remotes) == 1 {
		return remotes[0].Ref, remotes[0].OID, nil
	}
	if len(remotes) > 1 {
		winner, selErr := s.selectCompatibleRemoteTip(ctx, remotes)
		if selErr != nil {
			return "", "", selErr
		}
		return winner.Ref, winner.OID, nil
	}
	return s.ArchiveRef(), "", nil
}

// Status produces an offline summary without modifying the repository.
func (s *Store) Status(ctx context.Context, refOverride string) (*StatusReport, error) {
	rep := &StatusReport{
		RepoDir:     s.RepoDir,
		CommonDir:   s.CommonDir,
		TargetRef:   s.ArchiveRef(),
		ActiveHooks: s.DetectReferenceTransactionHooks(ctx),
	}

	if refOverride != "" {
		if err := s.statusExplicit(ctx, rep, refOverride); err != nil {
			return rep, err
		}
		shared, err := s.AssessSharedRepository(ctx, rep.TargetRef)
		if err != nil && !errors.Is(err, ErrSymbolicRef) {
			return rep, err
		}
		if shared != nil {
			rep.SharedRepository = shared
		}
		return rep, nil
	}
	rep.PushRisks = s.InspectPushRisks(ctx)

	if isSym, target, symErr := s.directSymbolicRef(ctx, s.ArchiveRef()); symErr != nil {
		return rep, symErr
	} else if isSym {
		return rep, fmt.Errorf("%w: %s -> %s", ErrSymbolicRef, s.ArchiveRef(), target)
	}
	localTip, hasLocal, err := s.ResolveRefStrict(ctx, s.ArchiveRef())
	if err != nil {
		return nil, err
	}
	rep.LocalTip = localTip
	rep.HasLocal = hasLocal

	remotes, err := s.DiscoverRemoteArchives(ctx)
	if err != nil {
		return rep, err
	}
	rep.RemoteArchives = remotes

	if err := s.setSyncState(ctx, rep); err != nil {
		return rep, err
	}

	ref, oid, err := s.SelectArchiveRef(ctx, "")
	if err != nil {
		if !hasLocal && len(remotes) > 1 && errors.Is(err, ErrDivergedHistory) {
			rep.SyncState = "remotes_diverged"
			shared, assessErr := s.AssessSharedRepository(ctx, rep.TargetRef)
			if assessErr != nil {
				return rep, assessErr
			}
			rep.SharedRepository = shared
			return rep, nil
		}
		return rep, err
	}
	rep.TargetRef = ref
	shared, err := s.AssessSharedRepository(ctx, ref)
	if err != nil {
		return rep, err
	}
	rep.SharedRepository = shared
	if oid == "" {
		return rep, nil
	}

	m, err := s.ReadManifest(ctx, oid)
	if err != nil {
		return rep, err
	}
	if err := archive.ValidateManifest(m); err != nil {
		return rep, fmt.Errorf("%w: %s: %w", ErrInvalidArchive, ref, err)
	}
	rep.setManifest(m)
	return rep, nil
}

func (rep *StatusReport) setManifest(m *archive.Manifest) {
	rep.Origin = &m.Origin
	rep.FormatVersion = m.FormatVersion
	rep.APIVersion = m.APIVersion
	rep.Access = &m.Access
	rep.Run = &m.Run
	rep.Coverage = m.Coverage
	rep.Unconfirmed = m.Unconfirmed
	rep.ExcludedFamilies, rep.UnconfirmedByReason = summarizeCoverageMeta(m.Coverage, m.Unconfirmed)
	rep.Limitations = m.Limitations
}

// Verify runs offline integrity checks against the selected archive ref and reports
// coverage/completeness metadata separately.
func (s *Store) Verify(ctx context.Context, refOverride string) (*VerifyReport, error) {
	rep := &VerifyReport{
		Ref:         s.ArchiveRef(),
		IntegrityOK: false,
	}

	ref, oid, err := s.SelectArchiveRef(ctx, refOverride)
	if err != nil {
		if refOverride == "" && errors.Is(err, ErrDivergedHistory) {
			rep.SyncState = "remotes_diverged"
			return rep, nil
		}
		rep.IntegrityErrors = append(rep.IntegrityErrors, err.Error())
		return rep, err
	}
	rep.Ref = ref
	rep.TipOID = oid
	if oid == "" {
		rep.IntegrityErrors = append(rep.IntegrityErrors, "archive ref not found")
		return rep, fmt.Errorf("%w: archive ref %s not found", ErrInvalidArchive, ref)
	}

	// Detect shallow repository boundaries and partial-clone promisor configuration.
	if shallowOut, shErr := s.run(ctx, nil, nil, "rev-parse", "--is-shallow-repository"); shErr == nil {
		if strings.TrimSpace(string(shallowOut)) == "true" {
			rep.Shallow = true
			rep.IntegrityErrors = append(rep.IntegrityErrors, "repository is shallow; archive history portability is unverified")
		}
	}
	if pcOut, pcErr := s.run(ctx, nil, nil, "config", "--get-regexp", `^(extensions\.partialclone|remote\..*\.promisor)$`); pcErr == nil && strings.TrimSpace(string(pcOut)) != "" {
		rep.PartialClone = true
		rep.IntegrityErrors = append(rep.IntegrityErrors, "partial clone/promisor configuration detected; verify offline object completeness")
	}

	// Verify all reachable objects exist locally without triggering lazy fetch.
	missingOut, missErr := s.run(ctx, nil, nil, "rev-list", "--objects", "--missing=print", oid)
	if missErr != nil {
		rep.IntegrityErrors = append(rep.IntegrityErrors, classifyMissingOrError(missErr).Error())
	} else {
		var missing []string
		for _, line := range strings.Split(strings.TrimSpace(string(missingOut)), "\n") {
			if strings.HasPrefix(line, "?") {
				missing = append(missing, line)
			}
		}
		if len(missing) > 0 {
			rep.IntegrityErrors = append(rep.IntegrityErrors, fmt.Sprintf("%s: %s", ErrMissingObjects.Error(), strings.Join(missing, ", ")))
		}
	}

	// Verify full ancestry chain (0-parent root, 1-parent linear chain, disjoint from source HEAD).
	rootOID, count, ancErr := s.verifyAncestryChain(ctx, oid, true)
	if ancErr != nil {
		rep.IntegrityErrors = append(rep.IntegrityErrors, ancErr.Error())
	} else {
		rep.RootOID = rootOID
		rep.CommitCount = count
	}

	// Run full fsck ignoring unrelated dangling objects from interrupted writes.
	if _, fsckErr := s.run(ctx, nil, nil, "fsck", "--full", "--no-dangling"); fsckErr != nil {
		rep.IntegrityErrors = append(rep.IntegrityErrors, "git fsck --full --no-dangling failed: "+fsckErr.Error())
	}

	// Read and strictly validate the entire tree including schemas, JSON, relationships, and Markdown.
	files, readErr := s.ReadTreeBlobs(ctx, oid)
	if readErr != nil {
		rep.IntegrityErrors = append(rep.IntegrityErrors, readErr.Error())
	} else {
		snap, details, valErr := archive.ParseAndValidateTree(files)
		rep.HasAdditiveFields = details.HasAdditiveFields
		rep.AdditiveFiles = details.AdditiveFiles
		if valErr != nil {
			rep.IntegrityErrors = append(rep.IntegrityErrors, valErr.Error())
		} else {
			rep.Origin = &snap.Manifest.Origin
			rep.APIVersion = snap.Manifest.APIVersion
			rep.Access = &snap.Manifest.Access
			rep.Run = &snap.Manifest.Run
			rep.RunMode = snap.Manifest.Run.Mode
			rep.Coverage = snap.Manifest.Coverage
			rep.UnconfirmedCount = len(snap.Manifest.Unconfirmed)
			rep.ExcludedFamilies, rep.UnconfirmedByReason = summarizeCoverageMeta(snap.Manifest.Coverage, snap.Manifest.Unconfirmed)
			rep.Limitations = snap.Manifest.Limitations
		}
	}

	if len(rep.IntegrityErrors) == 0 {
		rep.IntegrityOK = true
		return rep, nil
	}
	if strings.Contains(strings.Join(rep.IntegrityErrors, " "), ErrMissingObjects.Error()) {
		return rep, fmt.Errorf("%w: %s", ErrMissingObjects, strings.Join(rep.IntegrityErrors, "; "))
	}
	return rep, fmt.Errorf("%w: %s", ErrInvalidArchive, strings.Join(rep.IntegrityErrors, "; "))
}

// ListItems returns a sorted summary list of archived issues and pull requests.
func (s *Store) ListItems(ctx context.Context, refOverride string) ([]string, error) {
	_, oid, err := s.SelectArchiveRef(ctx, refOverride)
	if err != nil {
		return nil, err
	}
	if oid == "" {
		return nil, fmt.Errorf("%w: archive not initialized", ErrInvalidArchive)
	}
	files, err := s.ReadTreeBlobs(ctx, oid)
	if err != nil {
		return nil, err
	}
	snap, _, err := archive.ParseAndValidateTree(files)
	if err != nil {
		return nil, err
	}
	issues := append([]archive.Issue(nil), snap.Issues...)
	sort.Slice(issues, func(i, j int) bool { return issues[i].Number < issues[j].Number })
	pulls := append([]archive.PullRequest(nil), snap.PullRequests...)
	sort.Slice(pulls, func(i, j int) bool { return pulls[i].Number < pulls[j].Number })

	lines := make([]string, 0, len(issues)+len(pulls))
	for _, iss := range issues {
		lines = append(lines, fmt.Sprintf("issue #%d [%s] %s", iss.Number, iss.State, iss.Title))
	}
	for _, pr := range pulls {
		state := pr.State
		if pr.MergedAt != nil {
			state = "merged"
		}
		lines = append(lines, fmt.Sprintf("pr    #%d [%s] %s", pr.Number, state, pr.Title))
	}
	return lines, nil
}

// ReadFile reads one validated archive path directly from the Git tree without touching the worktree.
func (s *Store) ReadFile(ctx context.Context, refOverride, archivePath string) ([]byte, error) {
	if _, err := archive.ClassifyPath(archivePath); err != nil {
		return nil, err
	}
	_, oid, err := s.SelectArchiveRef(ctx, refOverride)
	if err != nil {
		return nil, err
	}
	if oid == "" {
		return nil, fmt.Errorf("%w: archive not initialized", ErrInvalidArchive)
	}
	raw, err := s.run(ctx, nil, nil, "cat-file", "-p", oid+":"+archivePath)
	if err != nil {
		return nil, classifyMissingOrError(err)
	}
	return raw, nil
}

// LoadSnapshot resolves the archive ref and returns its strictly parsed and validated snapshot.
// When no archive exists yet, it returns (ref, "", nil, nil).
func (s *Store) LoadSnapshot(ctx context.Context, refOverride string) (ref string, oid string, snap *archive.Snapshot, err error) {
	ref, oid, err = s.SelectArchiveRef(ctx, refOverride)
	if err != nil {
		return ref, "", nil, err
	}
	if oid == "" {
		return ref, "", nil, nil
	}
	files, err := s.ReadTreeBlobs(ctx, oid)
	if err != nil {
		return ref, oid, nil, err
	}
	snap, _, err = archive.ParseAndValidateTree(files)
	if err != nil {
		return ref, oid, nil, err
	}
	return ref, oid, snap, nil
}
