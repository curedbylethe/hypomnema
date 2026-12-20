package gitstore

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// PublishOptions controls safety confirmations and testability hooks during snapshot publication.
type PublishOptions struct {
	AcknowledgeDisclosure        bool
	AllowOwnerOrVisibilityChange bool
	CommitMessage                string
	// ExpectedParentOID pins the parent commit OID loaded before collection ("" requires an
	// uninitialized archive with no local or remote tips). Nil preserves backward compatibility.
	ExpectedParentOID *string
	// ExpectedSharedRepositoryState pins the shared-repository assessment observed before
	// collection. Empty skips the pre-check comparison (Publish still assesses its own state).
	ExpectedSharedRepositoryState string
	// AcknowledgeSharedRepositoryRef acknowledges shared Jujutsu repository risk for this exact
	// selected ref and this operation only. It is never persisted.
	AcknowledgeSharedRepositoryRef string
	// AfterPrepareHook runs after `update-ref` acknowledges `prepare: ok` and before `commit` is sent.
	// Returning an error aborts the transaction cleanly (unless the hook killed cmd directly).
	AfterPrepareHook func(ctx context.Context, cmd *exec.Cmd, stdin io.WriteCloser) error
}

// PublishResult summarizes the outcome of a snapshot publication transaction.
type PublishResult struct {
	Ref              string   `json:"ref"`
	TipOID           string   `json:"tip_oid"`
	ParentOID        string   `json:"parent_oid"`
	TreeOID          string   `json:"tree_oid"`
	Changed          bool     `json:"changed"`
	Initialized      bool     `json:"initialized"`
	SeededFromRemote string   `json:"seeded_from_remote"`
	SubtreesReused   int      `json:"subtrees_reused"`
	SubtreesCreated  int      `json:"subtrees_created"`
	BlobsWritten     int      `json:"blobs_written"`
	ActiveHooks      []string `json:"active_hooks"`
	Warnings         []string `json:"warnings"`
}

// PublishError reports the verified outcome of a failed or canceled publication transaction.
type PublishError struct {
	Err               error
	Committed         bool
	VerifiedUnchanged bool
	TipOID            string
}

func (e *PublishError) Error() string { return e.Err.Error() }
func (e *PublishError) Unwrap() error { return e.Err }

// Publish validates snap, constructs an incremental Git tree, commits it on the independent
// orphan archive branch, and publishes via an atomic conditional update-ref transaction.
func (s *Store) Publish(ctx context.Context, snap *archive.Snapshot, opts PublishOptions) (PublishResult, error) {
	res := PublishResult{Ref: s.ArchiveRef()}

	// 1. Validate snapshot and render canonical tree in memory before touching Git objects.
	files, err := archive.RenderTree(snap)
	if err != nil {
		return res, err
	}

	// 2. Check ownership, worktree occupancy, local tip, and remote-tracking archive tips.
	if err := s.CheckBranchOwnership(ctx); err != nil {
		return res, err
	}
	localTip, hasLocal, err := s.ResolveRefStrict(ctx, s.ArchiveRef())
	if err != nil {
		return res, err
	}
	sharedReport, err := s.checkSharedRepository(ctx, s.ArchiveRef(), opts)
	if err != nil {
		return res, err
	}
	remoteCandidates, err := s.DiscoverRemoteArchives(ctx)
	if err != nil {
		return res, err
	}

	parentOID := ""
	parentTreeOID := ""

	if hasLocal {
		if _, _, err := s.VerifyAncestryChain(ctx, localTip); err != nil {
			return res, err
		}
		parentOID = localTip
		// Check local tip against discovered remote-tracking tips for divergence or staleness.
		for _, rc := range remoteCandidates {
			if rc.OID == localTip {
				continue
			}
			localIsAnc, err := s.IsAncestor(ctx, localTip, rc.OID)
			if err != nil {
				return res, err
			}
			if localIsAnc {
				return res, fmt.Errorf("%w: local %s is behind %s (%s)", ErrLocalBehindRemote, localTip, rc.Ref, rc.OID)
			}
			remoteIsAnc, err := s.IsAncestor(ctx, rc.OID, localTip)
			if err != nil {
				return res, err
			}
			if !remoteIsAnc {
				return res, fmt.Errorf("%w: local %s diverged from %s (%s)", ErrDivergedHistory, localTip, rc.Ref, rc.OID)
			}
		}
	} else {
		// No local branch yet: check remote-tracking archives before creating a root.
		if len(remoteCandidates) > 0 {
			winner, err := s.selectCompatibleRemoteTip(ctx, remoteCandidates)
			if err != nil {
				return res, err
			}
			parentOID = winner.OID
			res.SeededFromRemote = winner.Ref
		} else {
			if opts.ExpectedParentOID != nil && *opts.ExpectedParentOID != "" {
				return res, fmt.Errorf("%w: archive tip moved from %s to <uninitialized> during collection", ErrConcurrentModification, *opts.ExpectedParentOID)
			}
			if !opts.AcknowledgeDisclosure {
				return res, fmt.Errorf("%w: first write creates local branch %s; subsequent broad pushes or mirrors may expose archive history (pass --acknowledge-disclosure)", ErrDisclosureNotAcknowledged, s.ArchiveRef())
			}
			res.Initialized = true
		}
	}

	if opts.ExpectedParentOID != nil {
		if *opts.ExpectedParentOID == "" {
			if hasLocal || len(remoteCandidates) > 0 {
				return res, fmt.Errorf("%w: expected uninitialized archive, found existing tip", ErrConcurrentModification)
			}
		} else if parentOID != *opts.ExpectedParentOID {
			return res, fmt.Errorf("%w: archive tip moved from %s to %s during collection", ErrConcurrentModification, *opts.ExpectedParentOID, parentOID)
		}
	}

	if parentOID != "" {
		parentManifest, err := s.ReadManifest(ctx, parentOID)
		if err != nil {
			return res, err
		}
		if err := CheckOriginCompatibility(parentManifest.Origin, snap.Manifest.Origin, opts.AllowOwnerOrVisibilityChange); err != nil {
			return res, err
		}
		if hasLocal {
			for _, candidate := range remoteCandidates {
				if err := checkOriginIdentity(parentManifest.Origin, candidate.Origin); err != nil {
					return res, fmt.Errorf("remote archive %s: %w", candidate.Ref, err)
				}
			}
		}
		oldFiles, err := s.ReadTreeBlobs(ctx, parentOID)
		if err != nil {
			return res, err
		}
		if err := archive.CheckTreeAdditivePreservation(oldFiles, files); err != nil {
			return res, err
		}
		treeOut, err := s.run(ctx, nil, nil, "rev-parse", parentOID+"^{tree}")
		if err != nil {
			return res, err
		}
		parentTreeOID = strings.TrimSpace(string(treeOut))
	}

	// Collect push-risk warnings and active hook metadata (read-only).
	res.Warnings = s.InspectPushRiskWarnings(ctx)
	res.ActiveHooks = s.DetectReferenceTransactionHooks(ctx)

	// 3. Build tree incrementally reusing unchanged subtree OIDs.
	treeStats, err := s.BuildTreeIncremental(ctx, parentTreeOID, files)
	if err != nil {
		return res, err
	}
	res.TreeOID = treeStats.TreeOID
	res.ParentOID = parentOID
	res.SubtreesReused = treeStats.SubtreesReused
	res.SubtreesCreated = treeStats.SubtreesCreated
	res.BlobsWritten = treeStats.BlobsWritten

	// Skip creating a duplicate commit when the candidate tree is identical to parent.
	if parentOID != "" && treeStats.TreeOID == parentTreeOID {
		if hasLocal {
			res.TipOID = localTip
			res.Changed = false
			return res, nil
		}
		// Seed local branch directly to the compatible remote tip with no extra commit.
		if err := s.commitRefTransaction(ctx, snap.Manifest.Run.End, "", parentOID, opts, sharedReport.State); err != nil {
			var pe *PublishError
			if errors.As(err, &pe) && pe.Committed {
				res.TipOID = pe.TipOID
				res.Changed = true
			}
			return res, err
		}
		res.TipOID = parentOID
		res.Changed = true
		return res, nil
	}

	// 4. Create the commit object with explicit archive identity (respecting repository signing policy).
	msg := opts.CommitMessage
	if msg == "" {
		msg = fmt.Sprintf("hypomnema: %s snapshot %s (%s)", snap.Manifest.Run.Mode, snap.Manifest.Run.Start, snap.Manifest.Origin.Slug)
	}
	commitArgs := []string{"commit-tree", treeStats.TreeOID}
	if parentOID != "" {
		commitArgs = append(commitArgs, "-p", parentOID)
	}
	commitArgs = append(commitArgs, "-m", msg)
	commitEnv := WithArchiveIdentity(s.BaseEnv, snap.Manifest.Run.End)
	commitOut, err := s.run(ctx, commitEnv, nil, commitArgs...)
	if err != nil {
		return res, classifyCommitError(err)
	}
	newOID := strings.TrimSpace(string(commitOut))

	// 5. Publish atomically via conditional update-ref --no-deref --stdin transaction.
	expectedOld := ""
	if hasLocal {
		expectedOld = localTip
	}
	if err := s.commitRefTransaction(ctx, snap.Manifest.Run.End, expectedOld, newOID, opts, sharedReport.State); err != nil {
		var pe *PublishError
		if errors.As(err, &pe) && pe.Committed {
			res.TipOID = pe.TipOID
			res.Changed = true
		}
		return res, err
	}
	res.TipOID = newOID
	res.Changed = true
	return res, nil
}

func (s *Store) selectCompatibleRemoteTip(ctx context.Context, candidates []RemoteArchiveCandidate) (RemoteArchiveCandidate, error) {
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	// Multiple remote-tracking tips: pick the unique descendant if all others are ancestors.
	for i, c := range candidates {
		allAnc := true
		for j, other := range candidates {
			if i == j {
				continue
			}
			ok, err := s.IsAncestor(ctx, other.OID, c.OID)
			if err != nil {
				return RemoteArchiveCandidate{}, err
			}
			if !ok {
				allAnc = false
				break
			}
		}
		if allAnc {
			for _, other := range candidates {
				if err := checkOriginIdentity(c.Origin, other.Origin); err != nil {
					return RemoteArchiveCandidate{}, fmt.Errorf("remote archive %s: %w", other.Ref, err)
				}
			}
			return c, nil
		}
	}
	var refs []string
	for _, c := range candidates {
		refs = append(refs, fmt.Sprintf("%s=%s", c.Ref, c.OID))
	}
	return RemoteArchiveCandidate{}, fmt.Errorf("%w: remote-tracking archives diverged: %s", ErrDivergedHistory, strings.Join(refs, ", "))
}

const refRecoveryTimeout = 5 * time.Second

func newPublishError(ctx context.Context, err error, committed, unchanged bool, tip string) error {
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		err = fmt.Errorf("%w: %w", ctxErr, err)
	}
	return &PublishError{Err: err, Committed: committed, VerifiedUnchanged: unchanged, TipOID: tip}
}

func (s *Store) commitRefTransaction(ctx context.Context, timestamp, expectedOld, newOID string, opts PublishOptions, expectedSharedState string) error {
	args := s.gitArgs("update-ref", "--no-deref", "--stdin", "-m", "hypomnema: publish archive snapshot")
	cmd := exec.CommandContext(ctx, s.GitBin, args...)
	cmd.Env = WithArchiveIdentity(s.BaseEnv, timestamp)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return newPublishError(ctx, err, false, true, "")
	}
	// EOF lets Git release prepared ref locks before cancellation escalates to a kill.
	cmd.Cancel = stdin.Close
	cmd.WaitDelay = refRecoveryTimeout
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return newPublishError(ctx, err, false, true, "")
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return newPublishError(ctx, err, false, true, "")
	}
	reader := bufio.NewReader(stdout)

	readAck := func(want string) error {
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			return fmt.Errorf("missing %q ack: %w", want, readErr)
		}
		got := strings.TrimSpace(line)
		if got != want {
			return fmt.Errorf("expected %q, got %q", want, got)
		}
		return nil
	}

	abortAndWait := func(cause error) error {
		_, _ = io.WriteString(stdin, "abort\n")
		_ = stdin.Close()
		_ = cmd.Wait()
		return cause
	}

	if _, err := io.WriteString(stdin, "start\n"); err != nil {
		return newPublishError(ctx, abortAndWait(err), false, true, "")
	}
	if err := readAck("start: ok"); err != nil {
		_ = stdin.Close()
		_ = cmd.Wait()
		return newPublishError(ctx, classifyRefTxError(err, stderr.String()), false, true, "")
	}

	var updateLine string
	if expectedOld == "" {
		updateLine = fmt.Sprintf("create %s %s\n", s.ArchiveRef(), newOID)
	} else {
		updateLine = fmt.Sprintf("update %s %s %s\n", s.ArchiveRef(), newOID, expectedOld)
	}
	if _, err := io.WriteString(stdin, updateLine+"prepare\n"); err != nil {
		return newPublishError(ctx, abortAndWait(err), false, true, "")
	}
	if err := readAck("prepare: ok"); err != nil {
		_ = stdin.Close()
		_ = cmd.Wait()
		return newPublishError(ctx, classifyRefTxError(err, stderr.String()), false, true, "")
	}

	// Re-check symbolic status and worktree occupancy while the ref lock is held.
	if err := s.CheckBranchOwnership(ctx); err != nil {
		return newPublishError(ctx, abortAndWait(err), false, true, "")
	}
	if opts.AfterPrepareHook != nil {
		if err := opts.AfterPrepareHook(ctx, cmd, stdin); err != nil {
			// Attempt clean abort only if stdin is still open and process is alive.
			_, _ = io.WriteString(stdin, "abort\n")
			_ = stdin.Close()
			_ = cmd.Wait()
			return newPublishError(ctx, err, false, true, "")
		}
	}

	// Re-check shared-repository markers and cached peers at the final publication boundary.
	if sharedNow, err := s.AssessSharedRepository(ctx, s.ArchiveRef()); err != nil {
		return newPublishError(ctx, abortAndWait(err), false, true, "")
	} else if sharedNow.State != expectedSharedState {
		return newPublishError(ctx, abortAndWait(fmt.Errorf("%w: repository sharing state changed before commit (expected %s, got %s)", ErrSharedRepositoryChanged, expectedSharedState, sharedNow.State)), false, true, "")
	}

	if err := ctx.Err(); err != nil {
		return newPublishError(ctx, abortAndWait(err), false, true, "")
	}

	if _, err := io.WriteString(stdin, "commit\n"); err != nil {
		_ = stdin.Close()
		_ = cmd.Wait()
		return s.handleLostCommitAck(ctx, expectedOld, newOID, classifyRefTxError(err, stderr.String()))
	}
	commitAckErr := readAck("commit: ok")
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if commitAckErr != nil || waitErr != nil {
		combined := commitAckErr
		if combined == nil {
			combined = waitErr
		}
		return s.handleLostCommitAck(ctx, expectedOld, newOID, classifyRefTxError(combined, stderr.String()))
	}

	verifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refRecoveryTimeout)
	defer cancel()
	actual, ok, err := s.ResolveRefStrict(verifyCtx, s.ArchiveRef())
	if err != nil {
		return newPublishError(ctx, err, false, false, "")
	}
	if !ok || actual != newOID {
		return newPublishError(ctx, fmt.Errorf("%w: expected %s to resolve to %s, got %q (exists=%t)", ErrConcurrentModification, s.ArchiveRef(), newOID, actual, ok), false, false, "")
	}
	if ctx.Err() != nil {
		return newPublishError(ctx, ctx.Err(), true, false, actual)
	}
	return nil
}

// handleLostCommitAck conservatively re-reads the archive ref after an ambiguous commit ack.
// Only treat the write as succeeded if the ref points to newOID or a descendant of newOID.
func (s *Store) handleLostCommitAck(ctx context.Context, expectedOld, newOID string, cause error) error {
	recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refRecoveryTimeout)
	defer cancel()
	committed, unchanged, tip := s.classifyRefAfterLostAck(recoveryCtx, expectedOld, newOID)
	if committed {
		if ctx.Err() != nil {
			return newPublishError(ctx, cause, true, false, tip)
		}
		return nil
	}
	return newPublishError(ctx, cause, false, unchanged, tip)
}

func (s *Store) classifyRefAfterLostAck(ctx context.Context, expectedOld, newOID string) (committed, unchanged bool, tip string) {
	actual, ok, err := s.ResolveRefStrict(ctx, s.ArchiveRef())
	if err != nil {
		return false, false, ""
	}
	if ok {
		tip = actual
		if actual == newOID {
			return true, false, tip
		}
		if isAnc, ancErr := s.IsAncestor(ctx, newOID, actual); ancErr == nil && isAnc {
			return true, false, tip
		}
	}
	if (!ok && expectedOld == "") || (ok && actual == expectedOld) {
		return false, true, tip
	}
	return false, false, tip
}

func classifyCommitError(err error) error {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "gpg") || strings.Contains(msg, "sign") {
		return fmt.Errorf("commit signing failed (repository signing policy respected): %w", err)
	}
	return err
}

func classifyRefTxError(err error, stderr string) error {
	trimmedErr := strings.TrimSpace(stderr)
	wrapped := err
	if trimmedErr != "" {
		wrapped = fmt.Errorf("%w (stderr: %s)", err, trimmedErr)
	}
	msg := strings.ToLower(wrapped.Error())
	switch {
	case strings.Contains(msg, "hook declined") || strings.Contains(msg, "ref updates aborted by hook") || strings.Contains(msg, "reference-transaction"):
		return fmt.Errorf("%w: %w", ErrHookRejected, wrapped)
	case strings.Contains(msg, ".lock"):
		return fmt.Errorf("%w: %w", ErrLockContention, wrapped)
	case strings.Contains(msg, "is at ") || strings.Contains(msg, "cannot lock ref") || strings.Contains(msg, "already exists"):
		if strings.Contains(msg, "file exists") || strings.Contains(msg, "unable to create") {
			return fmt.Errorf("%w: %w", ErrLockContention, wrapped)
		}
		return fmt.Errorf("%w: %w", ErrConcurrentModification, wrapped)
	default:
		return wrapped
	}
}
