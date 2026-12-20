package gitstore

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeJujutsuTarget(t *testing.T, root, target string) {
	t.Helper()
	store := filepath.Join(root, ".jj", "repo", "store")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "git_target"), []byte(target), 0o644); err != nil {
		t.Fatal(err)
	}
}

func repoSnapshotState(t *testing.T, dir string, env []string) string {
	t.Helper()
	head := runGitTest(t, dir, env, "rev-parse", "HEAD")
	refs := runGitTest(t, dir, env, "for-each-ref", "--format=%(refname)=%(objectname)")
	status := runGitTest(t, dir, env, "status", "--porcelain=v1")
	app := fileHash(t, filepath.Join(dir, "app.txt"))
	return strings.Join([]string{head, refs, status, app}, "\n---\n")
}

func TestSharedRepositoryMarkersSubdirectoryAndScopedConsent(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	sub := filepath.Join(repoDir, "nested", "dir")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := Open(ctx, sub, OpenOptions{Env: env})
	if err != nil {
		t.Fatalf("Open subdirectory: %v", err)
	}
	report, err := st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatalf("AssessSharedRepository: %v", err)
	}
	if report.Exposure != "none_detected" || report.RequiresAcknowledgment || report.TipPresent || report.SelectedRef != "refs/heads/forge-history" {
		t.Fatalf("unexpected absent-marker report: %+v", report)
	}
	if len(report.Limitations) == 0 || report.State == "" {
		t.Fatalf("expected limitations and state digest: %+v", report)
	}

	// Shared marker at repo root must be seen from a subdirectory.
	writeJujutsuTarget(t, repoDir, "../../../.git\n")
	report, err = st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatalf("AssessSharedRepository shared: %v", err)
	}
	if report.Exposure != "shared" || !report.RequiresAcknowledgment || len(report.Markers) != 1 || report.Markers[0].Kind != "shared" {
		t.Fatalf("unexpected shared report: %+v", report)
	}
	if !strings.HasSuffix(report.Markers[0].Worktree, repoDir) && report.Markers[0].Worktree != repoDir {
		t.Fatalf("expected marker at worktree root %s, got %s", repoDir, report.Markers[0].Worktree)
	}

	if _, err := st.CheckSharedRepository(ctx, st.ArchiveRef(), "", ""); !errors.Is(err, ErrSharedRepositoryNotAcknowledged) {
		t.Fatalf("expected ErrSharedRepositoryNotAcknowledged, got %v", err)
	}
	if _, err := st.CheckSharedRepository(ctx, st.ArchiveRef(), "", "refs/heads/forge-history-other"); !errors.Is(err, ErrSharedRepositoryNotAcknowledged) {
		t.Fatalf("expected wrong-ref acknowledgment refusal, got %v", err)
	}
	if _, err := st.CheckSharedRepository(ctx, st.ArchiveRef(), report.State, st.ArchiveRef()); err != nil {
		t.Fatalf("exact-ref acknowledgment should pass: %v", err)
	}

	before := repoSnapshotState(t, repoDir, env)
	base := loadFixture(t, "v1_baseline")
	if _, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true}); !errors.Is(err, ErrSharedRepositoryNotAcknowledged) {
		t.Fatalf("expected Publish refusal without shared-repo ack, got %v", err)
	}
	if _, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true, AcknowledgeSharedRepositoryRef: "refs/heads/forge-history-other"}); !errors.Is(err, ErrSharedRepositoryNotAcknowledged) {
		t.Fatalf("expected Publish refusal for another ref, got %v", err)
	}
	if _, exists, err := st.ResolveRefStrict(ctx, st.ArchiveRef()); err != nil || exists {
		t.Fatalf("refusal must not create archive ref: exists=%v err=%v", exists, err)
	}
	if after := repoSnapshotState(t, repoDir, env); after != before {
		t.Fatalf("refusal modified source repository:\nbefore=%s\nafter=%s", before, after)
	}

	res, err := st.Publish(ctx, base, PublishOptions{
		AcknowledgeDisclosure:          true,
		ExpectedSharedRepositoryState:  report.State,
		AcknowledgeSharedRepositoryRef: st.ArchiveRef(),
	})
	if err != nil || res.TipOID == "" || !res.Changed {
		t.Fatalf("scoped acknowledgment Publish failed: res=%+v err=%v", res, err)
	}
	status, err := st.Status(ctx, "")
	if err != nil || status.SharedRepository == nil || status.SharedRepository.Exposure != "shared" || status.SharedRepository.TipOID != res.TipOID {
		t.Fatalf("status missing shared report: status=%+v err=%v", status, err)
	}
}

func TestSharedRepositoryNamedArchiveRequiresItsOwnRefConsent(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env, ArchiveName: "replacement"})
	if err != nil {
		t.Fatal(err)
	}
	writeJujutsuTarget(t, repoDir, "../../../.git")

	const namedRef = "refs/heads/forge-history-replacement"
	if _, err := st.CheckSharedRepository(ctx, namedRef, "", ""); !errors.Is(err, ErrSharedRepositoryNotAcknowledged) {
		t.Fatalf("expected named ref refusal without acknowledgment, got %v", err)
	}
	if _, err := st.CheckSharedRepository(ctx, namedRef, "", "refs/heads/forge-history"); !errors.Is(err, ErrSharedRepositoryNotAcknowledged) {
		t.Fatalf("default-ref acknowledgment must not authorize named ref: %v", err)
	}
	base := loadFixture(t, "v1_baseline")
	if _, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true, AcknowledgeSharedRepositoryRef: "refs/heads/forge-history"}); !errors.Is(err, ErrSharedRepositoryNotAcknowledged) {
		t.Fatalf("Publish must reject wrong-ref acknowledgment for named archive, got %v", err)
	}
	res, err := st.Publish(ctx, base, PublishOptions{
		AcknowledgeDisclosure:          true,
		AcknowledgeSharedRepositoryRef: namedRef,
	})
	if err != nil || res.Ref != namedRef || res.TipOID == "" {
		t.Fatalf("named archive scoped publish failed: res=%+v err=%v", res, err)
	}
}

func TestSharedRepositoryAmbiguousForeignAndLinkedWorktrees(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}

	jj := filepath.Join(repoDir, ".jj")
	// .jj as a regular file is ambiguous.
	if err := os.WriteFile(jj, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := st.AssessSharedRepository(ctx, "")
	if err != nil || report.Exposure != "unknown" || !report.RequiresAcknowledgment || len(report.Markers) != 1 || report.Markers[0].Kind != "ambiguous" {
		t.Fatalf("ambiguous .jj file report=%+v err=%v", report, err)
	}
	if err := os.Remove(jj); err != nil {
		t.Fatal(err)
	}

	// Missing git_target, empty git_target, and dangling target are ambiguous.
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T)
		expect string
	}{
		{
			name: "missing git_target",
			setup: func(t *testing.T) {
				if err := os.MkdirAll(filepath.Join(jj, "repo", "store"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			expect: "missing",
		},
		{
			name:   "empty git_target",
			setup:  func(t *testing.T) { writeJujutsuTarget(t, repoDir, "  \n") },
			expect: "empty",
		},
		{
			name:   "dangling git_target",
			setup:  func(t *testing.T) { writeJujutsuTarget(t, repoDir, "../../../.git-missing") },
			expect: "missing or unresolvable",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.RemoveAll(jj)
			tc.setup(t)
			rep, err := st.AssessSharedRepository(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			if rep.Exposure != "unknown" || !rep.RequiresAcknowledgment || len(rep.Markers) != 1 || rep.Markers[0].Kind != "ambiguous" || !strings.Contains(rep.Markers[0].Detail, tc.expect) {
				t.Fatalf("unexpected ambiguous report: %+v", rep)
			}
		})
	}
	_ = os.RemoveAll(jj)

	// Marker pointing to an existing unrelated repository is stale/foreign and non-blocking.
	otherDir := t.TempDir()
	runGitTest(t, otherDir, env, "init", "-b", "main")
	writeJujutsuTarget(t, repoDir, filepath.Join(otherDir, ".git"))
	report, err = st.AssessSharedRepository(ctx, "")
	if err != nil || report.Exposure != "none_detected" || report.RequiresAcknowledgment || len(report.Markers) != 1 || report.Markers[0].Kind != "foreign" {
		t.Fatalf("foreign marker report=%+v err=%v", report, err)
	}
	if _, err := st.CheckSharedRepository(ctx, st.ArchiveRef(), "", ""); err != nil {
		t.Fatalf("foreign stale marker should not require acknowledgment: %v", err)
	}
	_ = os.RemoveAll(jj)

	// A linked administrative directory without commondir has unresolved ownership.
	fakeAdmin := filepath.Join(t.TempDir(), "worktrees", "admin")
	if err := os.MkdirAll(fakeAdmin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJujutsuTarget(t, repoDir, fakeAdmin)
	report, err = st.AssessSharedRepository(ctx, "")
	if err != nil || report.Exposure != "unknown" || !report.RequiresAcknowledgment || len(report.Markers) != 1 || report.Markers[0].Kind != "ambiguous" {
		t.Fatalf("unresolved ownership report=%+v err=%v", report, err)
	}
	_ = os.RemoveAll(jj)

	// Shared marker inside a linked worktree is detected from the main worktree.
	linked := filepath.Join(t.TempDir(), "linked")
	runGitTest(t, repoDir, env, "worktree", "add", "-b", "linked-branch", linked)
	// git_target naming the linked worktree's .git file resolves to its administrative
	// directory, which shares the main worktree's common directory.
	writeJujutsuTarget(t, linked, filepath.Join(linked, ".git"))
	report, err = st.AssessSharedRepository(ctx, "")
	if err != nil || report.Exposure != "shared" || !report.RequiresAcknowledgment {
		t.Fatalf("linked .git file report=%+v err=%v", report, err)
	}
	writeJujutsuTarget(t, linked, st.CommonDir)
	report, err = st.AssessSharedRepository(ctx, "")
	if err != nil || report.Exposure != "shared" || !report.RequiresAcknowledgment {
		t.Fatalf("linked shared report=%+v err=%v", report, err)
	}
	foundLinked := false
	for _, marker := range report.Markers {
		if marker.Kind == "shared" && samePath(marker.Worktree, linked) {
			foundLinked = true
		}
	}
	if !foundLinked {
		t.Fatalf("expected shared linked-worktree marker in report: %+v", report)
	}

	// Removing an inaccessible linked worktree produces blocking uncertainty.
	if err := os.RemoveAll(linked); err != nil {
		t.Fatal(err)
	}
	report, err = st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if !report.RequiresAcknowledgment || len(report.Uncertainty) == 0 || report.Exposure != "unknown" {
		t.Fatalf("expected uncertainty for vanished linked worktree: %+v", report)
	}
}

func TestSharedRepositoryChangedDuringWriteAndExpectedState(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	writeJujutsuTarget(t, repoDir, "../../../.git")
	report, err := st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatal(err)
	}

	base := loadFixture(t, "v1_baseline")
	res, err := st.Publish(ctx, base, PublishOptions{
		AcknowledgeDisclosure:          true,
		ExpectedSharedRepositoryState:  report.State,
		AcknowledgeSharedRepositoryRef: st.ArchiveRef(),
	})
	if err != nil {
		t.Fatalf("baseline publish: %v", err)
	}

	// A competing state change between assessment and Publish is rejected.
	if err := os.WriteFile(filepath.Join(repoDir, ".jj", "repo", "store", "git_target"), []byte("../../../.git-missing"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Publish(ctx, base, PublishOptions{
		ExpectedSharedRepositoryState:  report.State,
		AcknowledgeSharedRepositoryRef: st.ArchiveRef(),
	}); !errors.Is(err, ErrSharedRepositoryChanged) {
		t.Fatalf("expected ErrSharedRepositoryChanged for changed precondition, got %v", err)
	}
	got, exists, err := st.ResolveRefStrict(ctx, st.ArchiveRef())
	if err != nil || !exists || got != res.TipOID {
		t.Fatalf("changed precondition moved ref: got=%q exists=%v err=%v", got, exists, err)
	}

	// Restore shared state, then change it in the publication hook; transaction must abort.
	writeJujutsuTarget(t, repoDir, "../../../.git")
	inc := loadFixture(t, "v1_incremental")
	_, err = st.Publish(ctx, inc, PublishOptions{
		AcknowledgeSharedRepositoryRef: st.ArchiveRef(),
		AfterPrepareHook: func(context.Context, *exec.Cmd, io.WriteCloser) error {
			return os.RemoveAll(filepath.Join(repoDir, ".jj"))
		},
	})
	if err == nil {
		t.Fatalf("expected changed-during-write error")
	}
	if !errors.Is(err, ErrSharedRepositoryChanged) {
		t.Fatalf("expected ErrSharedRepositoryChanged, got %v", err)
	}
	got, exists, err = st.ResolveRefStrict(ctx, st.ArchiveRef())
	if err != nil || !exists || got != res.TipOID {
		t.Fatalf("aborted write moved ref: got=%q exists=%v err=%v", got, exists, err)
	}
}

func TestSharedRepositoryPeersFollowSelectedRef(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	def, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}
	namedStore, err := Open(ctx, repoDir, OpenOptions{Env: env, ArchiveName: "replacement"})
	if err != nil {
		t.Fatal(err)
	}
	named, err := namedStore.Publish(ctx, loadFixture(t, "v1_incremental"), PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, env, "update-ref", "refs/remotes/origin/forge-history", def.TipOID)
	runGitTest(t, repoDir, env, "update-ref", "refs/remotes/origin/forge-history-replacement", named.TipOID)

	const namedRef = "refs/heads/forge-history-replacement"
	report, err := st.AssessSharedRepository(ctx, namedRef)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.CachedPeers) != 1 || report.CachedPeers[0].Ref != "refs/remotes/origin/forge-history-replacement" || report.CachedPeers[0].OID != named.TipOID {
		t.Fatalf("named peers=%+v", report.CachedPeers)
	}
	report, err = st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(report.CachedPeers) != 1 || report.CachedPeers[0].Ref != "refs/remotes/origin/forge-history" || report.CachedPeers[0].OID != def.TipOID {
		t.Fatalf("default peers=%+v", report.CachedPeers)
	}
	inv, err := st.StatusAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range inv.Archives {
		if entry.Ref != namedRef {
			continue
		}
		if entry.SharedRepository == nil || len(entry.SharedRepository.CachedPeers) != 1 || entry.SharedRepository.CachedPeers[0].Ref != "refs/remotes/origin/forge-history-replacement" {
			t.Fatalf("StatusAll named shared=%+v", entry.SharedRepository)
		}
	}
}

func TestSharedRepositoryStatePinsLocalRefPresenceAndOID(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	baseRes, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, env, "update-ref", "refs/remotes/origin/forge-history", baseRes.TipOID)
	report, err := st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if !report.TipPresent || report.TipOID != baseRes.TipOID {
		t.Fatalf("unexpected baseline report: %+v", report)
	}

	// A cached peer still points at A after the local ref disappears.
	runGitTest(t, repoDir, env, "update-ref", "-d", st.ArchiveRef())
	after, err := st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if after.State == report.State || after.TipPresent {
		t.Fatalf("state must pin local ref presence: before=%+v after=%+v", report, after)
	}
	if _, err := st.Publish(ctx, loadFixture(t, "v1_incremental"), PublishOptions{
		ExpectedSharedRepositoryState: report.State,
	}); !errors.Is(err, ErrSharedRepositoryChanged) {
		t.Fatalf("expected ErrSharedRepositoryChanged after local ref deletion, got %v", err)
	}
	if _, exists, err := st.ResolveRefStrict(ctx, st.ArchiveRef()); err != nil || exists {
		t.Fatalf("rejected publication recreated local ref: exists=%v err=%v", exists, err)
	}

	// Recreate the local ref at a different OID; the fingerprint must change too.
	runGitTest(t, repoDir, env, "update-ref", st.ArchiveRef(), baseRes.TipOID)
	otherOID := strings.TrimSpace(runGitTest(t, repoDir, env, "rev-parse", "HEAD"))
	runGitTest(t, repoDir, env, "update-ref", st.ArchiveRef(), otherOID)
	moved, err := st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if moved.State == report.State {
		t.Fatalf("state must pin local ref OID: before=%+v after=%+v", report, moved)
	}
}

func TestSharedRepositoryMarkerRequiresGitRecognizedTarget(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "not-a-git-dir")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJujutsuTarget(t, repoDir, target)
	report, err := st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if report.Exposure != "unknown" || !report.RequiresAcknowledgment || len(report.Markers) != 1 || report.Markers[0].Kind != "ambiguous" {
		t.Fatalf("unrecognized marker target must be ambiguous: %+v", report)
	}
	if _, err := st.CheckSharedRepository(ctx, st.ArchiveRef(), "", ""); !errors.Is(err, ErrSharedRepositoryNotAcknowledged) {
		t.Fatalf("ambiguous marker must require acknowledgment, got %v", err)
	}
}

func TestSharedRepositoryMarkerDetectsCaseAliasedGitDirectory(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(repoDir, ".GIT")
	if _, err := os.Stat(alias); err != nil {
		t.Skip("filesystem is case-sensitive")
	}
	writeJujutsuTarget(t, repoDir, "../../../.GIT")
	report, err := st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if report.Exposure != "shared" || !report.RequiresAcknowledgment || len(report.Markers) != 1 || report.Markers[0].Kind != "shared" {
		t.Fatalf("case-aliased Git directory must be shared: %+v", report)
	}
}

func TestSharedRepositoryPublishRejectsSymbolicTrackingRefDuringWrite(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	base, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, env, "remote", "add", "origin", "https://example.com/repo.git")
	const trackingRef = "refs/remotes/origin/forge-history"
	const backupRef = "refs/remotes/origin/backup"
	runGitTest(t, repoDir, env, "update-ref", trackingRef, base.TipOID)
	runGitTest(t, repoDir, env, "update-ref", backupRef, base.TipOID)
	report, err := st.AssessSharedRepository(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(report.CachedPeers) != 1 || report.CachedPeers[0].OID != base.TipOID {
		t.Fatalf("unexpected baseline peers: %+v", report.CachedPeers)
	}
	_, err = st.Publish(ctx, loadFixture(t, "v1_incremental"), PublishOptions{
		ExpectedSharedRepositoryState: report.State,
		AfterPrepareHook: func(context.Context, *exec.Cmd, io.WriteCloser) error {
			runGitTest(t, repoDir, env, "update-ref", "-d", trackingRef)
			runGitTest(t, repoDir, env, "symbolic-ref", trackingRef, backupRef)
			return nil
		},
	})
	if !errors.Is(err, ErrSymbolicRef) {
		t.Fatalf("expected ErrSymbolicRef for symbolic tracking ref at final check, got %v", err)
	}
	got, exists, err := st.ResolveRefStrict(ctx, st.ArchiveRef())
	if err != nil || !exists || got != base.TipOID {
		t.Fatalf("symbolic tracking ref changed local archive: got=%q exists=%v err=%v", got, exists, err)
	}
}

func TestSharedRepositoryRejectsDanglingSymbolicTrackingRef(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	runGitTest(t, repoDir, env, "remote", "add", "origin", "https://example.com/repo.git")
	runGitTest(t, repoDir, env, "symbolic-ref", "refs/remotes/origin/forge-history", "refs/remotes/origin/missing")
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AssessSharedRepository(ctx, ""); !errors.Is(err, ErrSymbolicRef) {
		t.Fatalf("expected ErrSymbolicRef for dangling symbolic tracking ref, got %v", err)
	}
}
