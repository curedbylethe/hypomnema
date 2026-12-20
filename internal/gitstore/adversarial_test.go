package gitstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

func cloneSnapshotWithLabelName(t *testing.T, base *archive.Snapshot, name string) *archive.Snapshot {
	t.Helper()
	raw, err := archive.RenderTree(base)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _, err := archive.ParseAndValidateTree(raw)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Labels[0].Name = name
	return parsed
}

func TestOrphanCommitsAndStrictSourceInvariance(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	runGitTest(t, repoDir, env, "branch", "feature")
	runGitTest(t, repoDir, env, "config", "custom.keep", "true")

	// Create staged index change and distinct unstaged working-tree change.
	if err := os.WriteFile(filepath.Join(repoDir, "app.txt"), []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, env, "add", "app.txt")
	if err := os.WriteFile(filepath.Join(repoDir, "app.txt"), []byte("unstaged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "untracked.txt"), []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	gitDir := filepath.Join(repoDir, ".git")
	before := map[string]string{
		"HEAD":      fileHash(t, filepath.Join(gitDir, "HEAD")),
		"main":      runGitTest(t, repoDir, env, "rev-parse", "refs/heads/main"),
		"feature":   runGitTest(t, repoDir, env, "rev-parse", "refs/heads/feature"),
		"index":     fileHash(t, filepath.Join(gitDir, "index")),
		"config":    fileHash(t, filepath.Join(gitDir, "config")),
		"app.txt":   fileHash(t, filepath.Join(repoDir, "app.txt")),
		"untracked": fileHash(t, filepath.Join(repoDir, "untracked.txt")),
	}

	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	res1, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}
	res2, err := st.Publish(ctx, loadFixture(t, "v1_incremental"), PublishOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Verify 0-parent root and 1-parent linear chain disjoint from main.
	parentsRoot := runGitTest(t, repoDir, env, "show", "-s", "--format=%P", res1.TipOID)
	if parentsRoot != "" {
		t.Fatalf("expected 0 parents on orphan root, got %q", parentsRoot)
	}
	parentsNext := runGitTest(t, repoDir, env, "show", "-s", "--format=%P", res2.TipOID)
	if parentsNext != res1.TipOID {
		t.Fatalf("expected single parent %s, got %q", res1.TipOID, parentsNext)
	}

	after := map[string]string{
		"HEAD":      fileHash(t, filepath.Join(gitDir, "HEAD")),
		"main":      runGitTest(t, repoDir, env, "rev-parse", "refs/heads/main"),
		"feature":   runGitTest(t, repoDir, env, "rev-parse", "refs/heads/feature"),
		"index":     fileHash(t, filepath.Join(gitDir, "index")),
		"config":    fileHash(t, filepath.Join(gitDir, "config")),
		"app.txt":   fileHash(t, filepath.Join(repoDir, "app.txt")),
		"untracked": fileHash(t, filepath.Join(repoDir, "untracked.txt")),
	}
	for k, want := range before {
		if after[k] != want {
			t.Errorf("source invariant violated for %s: before=%s after=%s", k, want, after[k])
		}
	}
}

func TestConcurrentWritersExactlyOneWinner(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	base := loadFixture(t, "v1_baseline")
	if _, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true}); err != nil {
		t.Fatal(err)
	}

	const n = 8
	snaps := make([]*archive.Snapshot, n)
	for i := 0; i < n; i++ {
		snaps[i] = cloneSnapshotWithLabelName(t, base, fmt.Sprintf("label-%d", i))
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, n)
	tips := make([]string, n)

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			r, pubErr := st.Publish(ctx, snaps[idx], PublishOptions{})
			errs[idx] = pubErr
			tips[idx] = r.TipOID
		}(i)
	}
	close(start)
	wg.Wait()

	winners := 0
	var winningTip string
	for i := 0; i < n; i++ {
		if errs[i] == nil {
			winners++
			winningTip = tips[i]
		} else if !errors.Is(errs[i], ErrConcurrentModification) && !errors.Is(errs[i], ErrLockContention) {
			t.Errorf("writer %d returned unexpected error: %v", i, errs[i])
		}
	}
	if winners != 1 {
		t.Fatalf("expected exactly 1 winning writer, got %d (errs=%v)", winners, errs)
	}
	actual := runGitTest(t, repoDir, env, "rev-parse", archive.ArchiveRef)
	if actual != winningTip {
		t.Fatalf("ref %s != winner %s", actual, winningTip)
	}
	if _, err := st.Verify(ctx, ""); err != nil {
		t.Fatalf("Verify after concurrent race: %v", err)
	}
}

func TestPreparedTransactionInterruptions(t *testing.T) {
	t.Run("explicit abort releases lock", func(t *testing.T) {
		ctx := context.Background()
		repoDir, env := initSourceRepo(t)
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		base := loadFixture(t, "v1_baseline")
		res1, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true})
		if err != nil {
			t.Fatal(err)
		}
		abortErr := errors.New("intentional abort")
		inc := loadFixture(t, "v1_incremental")
		_, err = st.Publish(ctx, inc, PublishOptions{
			AfterPrepareHook: func(ctx context.Context, cmd *exec.Cmd, stdin io.WriteCloser) error {
				return abortErr
			},
		})
		if !errors.Is(err, abortErr) {
			t.Fatalf("expected abortErr, got %v", err)
		}
		if got := runGitTest(t, repoDir, env, "rev-parse", archive.ArchiveRef); got != res1.TipOID {
			t.Fatalf("old tip not preserved: %s != %s", got, res1.TipOID)
		}
		// Next publish succeeds because abort released the lock.
		if _, err := st.Publish(ctx, inc, PublishOptions{}); err != nil {
			t.Fatalf("follow-up publish after abort failed: %v", err)
		}
	})

	t.Run("EOF while prepared retains old tip and releases lock", func(t *testing.T) {
		ctx := context.Background()
		repoDir, env := initSourceRepo(t)
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		base := loadFixture(t, "v1_baseline")
		res1, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true})
		if err != nil {
			t.Fatal(err)
		}
		inc := loadFixture(t, "v1_incremental")
		_, err = st.Publish(ctx, inc, PublishOptions{
			AfterPrepareHook: func(ctx context.Context, cmd *exec.Cmd, stdin io.WriteCloser) error {
				_ = stdin.Close()
				return errors.New("simulated EOF")
			},
		})
		if err == nil {
			t.Fatalf("expected failure on EOF")
		}
		if got := runGitTest(t, repoDir, env, "rev-parse", archive.ArchiveRef); got != res1.TipOID {
			t.Fatalf("old tip not preserved: %s != %s", got, res1.TipOID)
		}
		if _, err := st.Publish(ctx, inc, PublishOptions{}); err != nil {
			t.Fatalf("follow-up publish after EOF failed: %v", err)
		}
	})

	t.Run("SIGKILL leaves lock file and subsequent publish fails conservatively", func(t *testing.T) {
		ctx := context.Background()
		repoDir, env := initSourceRepo(t)
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		base := loadFixture(t, "v1_baseline")
		res1, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true})
		if err != nil {
			t.Fatal(err)
		}
		inc := loadFixture(t, "v1_incremental")
		_, err = st.Publish(ctx, inc, PublishOptions{
			AfterPrepareHook: func(ctx context.Context, cmd *exec.Cmd, stdin io.WriteCloser) error {
				if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
					return err
				}
				return errors.New("child killed")
			},
		})
		if err == nil {
			t.Fatalf("expected failure after SIGKILL")
		}
		if got := runGitTest(t, repoDir, env, "rev-parse", archive.ArchiveRef); got != res1.TipOID {
			t.Fatalf("old tip not preserved after SIGKILL: %s != %s", got, res1.TipOID)
		}
		lockPath := filepath.Join(st.CommonDir, "refs", "heads", "forge-history.lock")
		if _, statErr := os.Stat(lockPath); statErr != nil {
			t.Fatalf("expected stale lock file at %s after SIGKILL: %v", lockPath, statErr)
		}
		// Subsequent publish must fail conservatively and MUST NOT delete the lock file.
		if _, err := st.Publish(ctx, inc, PublishOptions{}); !errors.Is(err, ErrLockContention) {
			t.Fatalf("expected ErrLockContention with stale lock, got %v", err)
		}
		if _, statErr := os.Stat(lockPath); statErr != nil {
			t.Fatalf("lock file was unexpectedly removed: %v", statErr)
		}
	})
}

func TestPublishCancellationReportsOutcome(t *testing.T) {
	ctx := context.Background()

	t.Run("cancel while prepared leaves ref unchanged", func(t *testing.T) {
		repoDir, env := initSourceRepo(t)
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		res1, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true})
		if err != nil {
			t.Fatal(err)
		}
		inc := loadFixture(t, "v1_incremental")
		cancelCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err = st.Publish(cancelCtx, inc, PublishOptions{
			AfterPrepareHook: func(context.Context, *exec.Cmd, io.WriteCloser) error {
				cancel()
				return cancelCtx.Err()
			},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		var pe *PublishError
		if !errors.As(err, &pe) || pe.Committed || !pe.VerifiedUnchanged {
			t.Fatalf("expected verified-unmodified outcome, got %#v (err=%v)", pe, err)
		}
		if got := runGitTest(t, repoDir, env, "rev-parse", archive.ArchiveRef); got != res1.TipOID {
			t.Fatalf("old tip not preserved: %s != %s", got, res1.TipOID)
		}
	})

	t.Run("cancel after commit applied reports committed tip", func(t *testing.T) {
		repoDir, env := initSourceRepo(t)
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true}); err != nil {
			t.Fatal(err)
		}
		inc := loadFixture(t, "v1_incremental")
		marker := filepath.Join(t.TempDir(), "committed")
		hookDir := filepath.Join(repoDir, ".git", "hooks")
		if err := os.MkdirAll(hookDir, 0o755); err != nil {
			t.Fatal(err)
		}
		hookPath := filepath.Join(hookDir, "reference-transaction")
		script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"committed\" ]; then\n  : > %q\n  exec >/dev/null 2>&1\n  sleep 2\nfi\nexit 0\n", marker)
		if err := os.WriteFile(hookPath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		cancelCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		canceled := make(chan struct{})
		go func() {
			defer close(canceled)
			for {
				if _, statErr := os.Stat(marker); statErr == nil {
					cancel()
					return
				}
				select {
				case <-cancelCtx.Done():
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
		}()

		res, err := st.Publish(cancelCtx, inc, PublishOptions{})
		select {
		case <-canceled:
		case <-time.After(2 * time.Second):
			t.Fatal("never observed committed reference-transaction hook")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		var pe *PublishError
		if !errors.As(err, &pe) || !pe.Committed || pe.VerifiedUnchanged || pe.TipOID == "" {
			t.Fatalf("expected committed outcome with tip, got %#v (err=%v)", pe, err)
		}
		if res.TipOID != pe.TipOID || !res.Changed {
			t.Fatalf("publish result does not report committed tip: %+v vs %s", res, pe.TipOID)
		}
		if got := runGitTest(t, repoDir, env, "rev-parse", archive.ArchiveRef); got != pe.TipOID {
			t.Fatalf("archive ref %s != committed tip %s", got, pe.TipOID)
		}
	})
}

func TestSymbolicRefUnbornHeadAndUnrelatedBranch(t *testing.T) {
	ctx := context.Background()
	base := loadFixture(t, "v1_baseline")

	t.Run("symbolic archive ref rejected", func(t *testing.T) {
		repoDir, env := initSourceRepo(t)
		mainBefore := runGitTest(t, repoDir, env, "rev-parse", "refs/heads/main")
		runGitTest(t, repoDir, env, "symbolic-ref", archive.ArchiveRef, "refs/heads/main")
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true}); !errors.Is(err, ErrSymbolicRef) {
			t.Fatalf("expected ErrSymbolicRef, got %v", err)
		}
		if runGitTest(t, repoDir, env, "rev-parse", "refs/heads/main") != mainBefore {
			t.Fatalf("refs/heads/main was modified")
		}
	})

	t.Run("unborn HEAD targeting forge-history rejected", func(t *testing.T) {
		env := testEnv(t)
		dir := t.TempDir()
		runGitTest(t, dir, env, "init", "-b", archive.ArchiveBranch)
		st, err := Open(ctx, dir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true}); !errors.Is(err, ErrBranchCheckedOut) {
			t.Fatalf("expected ErrBranchCheckedOut, got %v", err)
		}
	})

	t.Run("unrelated existing forge-history branch rejected", func(t *testing.T) {
		repoDir, env := initSourceRepo(t)
		runGitTest(t, repoDir, env, "checkout", "--orphan", archive.ArchiveBranch)
		runGitTest(t, repoDir, env, "rm", "-rf", ".")
		if err := os.WriteFile(filepath.Join(repoDir, "notes.txt"), []byte("unrelated\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitTest(t, repoDir, env, "add", "notes.txt")
		runGitTest(t, repoDir, env, "commit", "-m", "unrelated orphan")
		runGitTest(t, repoDir, env, "checkout", "main")

		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true}); !errors.Is(err, ErrUnrelatedBranch) {
			t.Fatalf("expected ErrUnrelatedBranch, got %v", err)
		}
	})
}

func TestLinkedWorktrees(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	base := loadFixture(t, "v1_baseline")
	if _, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true}); err != nil {
		t.Fatal(err)
	}

	// Linked worktree on a source branch may publish safely without touching either worktree.
	wtSource := filepath.Join(t.TempDir(), "wt-source")
	runGitTest(t, repoDir, env, "worktree", "add", "-b", "wt-branch", wtSource, "main")
	stWT, err := Open(ctx, wtSource, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	inc := loadFixture(t, "v1_incremental")
	if _, err := stWT.Publish(ctx, inc, PublishOptions{}); err != nil {
		t.Fatalf("publish from linked source worktree failed: %v", err)
	}

	// Linked worktree checking out forge-history blocks publication from main repo.
	wtArchive := filepath.Join(t.TempDir(), "wt-archive")
	runGitTest(t, repoDir, env, "worktree", "add", wtArchive, archive.ArchiveBranch)
	inc2 := cloneSnapshotWithLabelName(t, inc, "after-wt-checkout")
	if _, err := st.Publish(ctx, inc2, PublishOptions{}); !errors.Is(err, ErrBranchCheckedOut) {
		t.Fatalf("expected ErrBranchCheckedOut when linked worktree checks out archive branch, got %v", err)
	}
}

func TestHostileInheritedEnvAndSecretStripping(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)

	for _, badVar := range []string{
		"GIT_OBJECT_DIRECTORY=/tmp/evil-obj",
		"GIT_DIR=/tmp/evil-dir",
		"GIT_WORK_TREE=/tmp/evil-wt",
		"GIT_INDEX_FILE=/tmp/evil-index",
		"GIT_CONFIG_PARAMETERS='core.pager=evil'",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_EXEC_PATH=/tmp/evil-exec-path",
	} {
		hostile := append(append([]string(nil), env...), badVar)
		if _, err := Open(ctx, repoDir, OpenOptions{Env: hostile}); !errors.Is(err, ErrHostileEnvironment) {
			t.Errorf("expected ErrHostileEnvironment for %s, got %v", badVar, err)
		}
	}

	// Legitimate GIT_EXEC_PATH matching clean `git --exec-path` must be accepted (git forge dispatch).
	execPath := runGitTest(t, repoDir, env, "--exec-path")
	withValidExecPath := append(append([]string(nil), env...), "GIT_EXEC_PATH="+execPath, "GITHUB_TOKEN=super-secret-token")
	st, err := Open(ctx, repoDir, OpenOptions{Env: withValidExecPath})
	if err != nil {
		t.Fatalf("Open with valid GIT_EXEC_PATH failed: %v", err)
	}

	// Test duplicate GIT_EXEC_PATH rejection.
	dupExec := append(append([]string(nil), env...), "GIT_EXEC_PATH=/tmp/evil-first", "GIT_EXEC_PATH="+execPath)
	if _, err := Open(ctx, repoDir, OpenOptions{Env: dupExec}); !errors.Is(err, ErrHostileEnvironment) {
		t.Fatalf("expected ErrHostileEnvironment for duplicate GIT_EXEC_PATH, got %v", err)
	}

	// Verify GITHUB_TOKEN never reaches child Git hooks.
	hookLog := filepath.Join(t.TempDir(), "hook-env.log")
	hookPath := filepath.Join(st.CommonDir, "hooks", "reference-transaction")
	hookScript := "#!/bin/sh\nenv > " + hookLog + "\nexit 0\n"
	if err := os.WriteFile(hookPath, []byte(hookScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true}); err != nil {
		t.Fatalf("Publish with env-inspecting hook failed: %v", err)
	}
	logged, err := os.ReadFile(hookLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logged), "super-secret-token") || strings.Contains(string(logged), "GITHUB_TOKEN") {
		t.Fatalf("secret leaked to Git child hook:\n%s", string(logged))
	}
}

func TestHookRejectionFilesystemAndNamedConfig(t *testing.T) {
	ctx := context.Background()

	t.Run("filesystem hook rejection", func(t *testing.T) {
		repoDir, env := initSourceRepo(t)
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		base := loadFixture(t, "v1_baseline")
		res1, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true})
		if err != nil {
			t.Fatal(err)
		}
		hookPath := filepath.Join(st.CommonDir, "hooks", "reference-transaction")
		if err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Publish(ctx, loadFixture(t, "v1_incremental"), PublishOptions{}); !errors.Is(err, ErrHookRejected) {
			t.Fatalf("expected ErrHookRejected, got %v", err)
		}
		if got := runGitTest(t, repoDir, env, "rev-parse", archive.ArchiveRef); got != res1.TipOID {
			t.Fatalf("old tip not preserved on hook rejection")
		}
	})

	t.Run("named config hook honored even when core.hooksPath=/dev/null", func(t *testing.T) {
		repoDir, env := initSourceRepo(t)
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		if m := gitVersionRe.FindStringSubmatch(st.GitVersion); m != nil {
			maj, _ := strconv.Atoi(m[1])
			min, _ := strconv.Atoi(m[2])
			if maj < 2 || (maj == 2 && min < 54) {
				t.Skipf("named config hooks require Git >= 2.54, got %s", st.GitVersion)
			}
		}
		base := loadFixture(t, "v1_baseline")
		res1, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true})
		if err != nil {
			t.Fatal(err)
		}
		runGitTest(t, repoDir, env, "config", "core.hooksPath", "/dev/null")
		runGitTest(t, repoDir, env, "config", "hook.deny.event", "reference-transaction")
		runGitTest(t, repoDir, env, "config", "hook.deny.command", "false")
		if _, err := st.Publish(ctx, loadFixture(t, "v1_incremental"), PublishOptions{}); !errors.Is(err, ErrHookRejected) {
			t.Fatalf("expected ErrHookRejected for named config hook, got %v", err)
		}
		if got := runGitTest(t, repoDir, env, "rev-parse", archive.ArchiveRef); got != res1.TipOID {
			t.Fatalf("old tip not preserved on named hook rejection")
		}
	})
}

func TestReplacementRefsMissingObjectsAndShallowBoundary(t *testing.T) {
	ctx := context.Background()

	t.Run("replacement refs ignored by verify", func(t *testing.T) {
		repoDir, env := initSourceRepo(t)
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		res1, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true})
		if err != nil {
			t.Fatal(err)
		}
		manifestOID := runGitTest(t, repoDir, env, "rev-parse", res1.TipOID+":manifest.json")
		fakeFile := filepath.Join(t.TempDir(), "fake.json")
		if err := os.WriteFile(fakeFile, []byte(`{"broken":true}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		fakeOID := runGitTest(t, repoDir, env, "hash-object", "-w", fakeFile)
		runGitTest(t, repoDir, env, "replace", manifestOID, fakeOID)

		// Verify passes with --no-replace-objects because real object is intact.
		if _, err := st.Verify(ctx, ""); err != nil {
			t.Fatalf("Verify should ignore refs/replace/*, got %v", err)
		}
	})

	t.Run("missing blob object fails verify", func(t *testing.T) {
		repoDir, env := initSourceRepo(t)
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		res1, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true})
		if err != nil {
			t.Fatal(err)
		}
		blobOID := runGitTest(t, repoDir, env, "rev-parse", res1.TipOID+":labels/311.json")
		objPath := filepath.Join(st.CommonDir, "objects", blobOID[:2], blobOID[2:])
		if err := os.Remove(objPath); err != nil {
			t.Fatal(err)
		}
		vrep, err := st.Verify(ctx, "")
		if !errors.Is(err, ErrMissingObjects) || vrep.IntegrityOK {
			t.Fatalf("expected ErrMissingObjects, got rep=%+v err=%v", vrep, err)
		}
	})

	t.Run("shallow clone boundary flagged by verify", func(t *testing.T) {
		repoDir, env := initSourceRepo(t)
		st, err := Open(ctx, repoDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Publish(ctx, loadFixture(t, "v1_incremental"), PublishOptions{}); err != nil {
			t.Fatal(err)
		}
		remoteDir := filepath.Join(t.TempDir(), "remote.git")
		runGitTest(t, repoDir, env, "init", "--bare", remoteDir)
		runGitTest(t, repoDir, env, "remote", "add", "origin", remoteDir)
		runGitTest(t, repoDir, env, "push", "origin", "refs/heads/forge-history:refs/heads/forge-history")

		shallowDir := filepath.Join(t.TempDir(), "shallow")
		runGitTest(t, t.TempDir(), env, "clone", "--depth", "1", "--branch", "forge-history", "file://"+remoteDir, shallowDir)
		stShallow, err := Open(ctx, shallowDir, OpenOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		vrep, err := stShallow.Verify(ctx, "")
		if err == nil || !vrep.Shallow || vrep.IntegrityOK {
			t.Fatalf("expected shallow boundary flag, got rep=%+v err=%v", vrep, err)
		}
	})
}

func TestPortabilityRemoteDiscoveryDivergenceAndPushRisks(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	res1, err := st.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}

	remoteDir := filepath.Join(t.TempDir(), "origin.git")
	runGitTest(t, repoDir, env, "init", "--bare", "-b", "main", remoteDir)
	runGitTest(t, repoDir, env, "remote", "add", "origin", remoteDir)

	// Narrow source push excludes forge-history and all archive objects.
	runGitTest(t, repoDir, env, "push", "origin", "refs/heads/main:refs/heads/main")
	if refs := runGitTest(t, remoteDir, env, "for-each-ref"); strings.Contains(refs, "forge-history") {
		t.Fatalf("narrow push leaked forge-history: %s", refs)
	}
	if _, err := exec.Command("git", "--git-dir="+remoteDir, "cat-file", "-e", res1.TipOID).CombinedOutput(); err == nil {
		t.Fatalf("narrow push leaked archive commit object %s", res1.TipOID)
	}

	// Explicit refspec push transfers forge-history; ordinary clone discovers it and works offline.
	runGitTest(t, repoDir, env, "push", "origin", "refs/heads/forge-history:refs/heads/forge-history")
	cloneDir := filepath.Join(t.TempDir(), "clone")
	runGitTest(t, t.TempDir(), env, "clone", remoteDir, cloneDir)
	if err := os.RemoveAll(remoteDir); err != nil {
		t.Fatal(err)
	}

	stClone, err := Open(ctx, cloneDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	status, err := stClone.Status(ctx, "")
	if err != nil || status.SyncState != "remote_only" || status.TargetRef != "refs/remotes/origin/forge-history" {
		t.Fatalf("clone failed remote-tracking discovery: status=%+v err=%v", status, err)
	}
	if _, err := stClone.Verify(ctx, ""); err != nil {
		t.Fatalf("offline verify on disconnected clone failed: %v", err)
	}

	// First local write in clone continues from remote-tracking tip (no second root!).
	resClone, err := stClone.Publish(ctx, loadFixture(t, "v1_incremental"), PublishOptions{})
	if err != nil {
		t.Fatalf("Publish in clone failed: %v", err)
	}
	if resClone.SeededFromRemote != "refs/remotes/origin/forge-history" || resClone.ParentOID != res1.TipOID {
		t.Fatalf("clone did not continue remote tip: %+v", resClone)
	}
	vrep, err := stClone.Verify(ctx, "")
	if err != nil || vrep.RootOID != res1.TipOID || vrep.CommitCount != 2 {
		t.Fatalf("clone ancestry broken: rep=%+v err=%v", vrep, err)
	}

	// Diverged local vs remote archive history must stop safely.
	otherSnap := cloneSnapshotWithLabelName(t, loadFixture(t, "v1_baseline"), "divergent-remote")
	otherTree, err := archive.RenderTree(otherSnap)
	if err != nil {
		t.Fatal(err)
	}
	treeStats, err := stClone.BuildTreeIncremental(ctx, "", otherTree)
	if err != nil {
		t.Fatal(err)
	}
	divOID := strings.TrimSpace(string(mustRunStore(t, ctx, stClone, WithArchiveIdentity(stClone.BaseEnv, "2026-12-19T12:00:00Z"),
		"commit-tree", treeStats.TreeOID, "-p", res1.TipOID, "-m", "divergent remote")))
	runGitTest(t, cloneDir, env, "update-ref", "refs/remotes/origin/forge-history", divOID)
	if _, err := stClone.Publish(ctx, cloneSnapshotWithLabelName(t, loadFixture(t, "v1_incremental"), "next"), PublishOptions{}); !errors.Is(err, ErrDivergedHistory) {
		t.Fatalf("expected ErrDivergedHistory, got %v", err)
	}

	// Push-risk audit detects mirror (bool "yes"), wildcard push refspec, push.default=matching,
	// multiple pushurl, pushInsteadOf, and insteadOf, while redacting HTTP and SCP credentials.
	runGitTest(t, repoDir, env, "config", "push.default", "matching")
	runGitTest(t, repoDir, env, "config", "remote.origin.mirror", "yes")
	runGitTest(t, repoDir, env, "config", "--add", "remote.origin.push", "refs/heads/*:refs/heads/*")
	runGitTest(t, repoDir, env, "config", "--add", "remote.origin.pushurl", "https://user:secret@example.com/a.git")
	runGitTest(t, repoDir, env, "config", "--add", "remote.origin.pushurl", "git:scpsecret@example.com:org/b.git")
	runGitTest(t, repoDir, env, "remote", "add", "mirror2", "https://orig.example/repo.git")
	runGitTest(t, repoDir, env, "config", "url.https://alt.example/.pushInsteadOf", "https://orig.example/")
	runGitTest(t, repoDir, env, "remote", "add", "mirror3", "https://orig3.example/repo.git")
	runGitTest(t, repoDir, env, "config", "url.https://alt3.example/.insteadOf", "https://orig3.example/")

	configBefore := fileHash(t, filepath.Join(repoDir, ".git", "config"))
	risks := st.InspectPushRisks(ctx)
	if fileHash(t, filepath.Join(repoDir, ".git", "config")) != configBefore {
		t.Fatalf("InspectPushRisks modified .git/config")
	}
	kinds := map[string]bool{}
	rewrittenRemotes := map[string]bool{}
	for _, r := range risks {
		kinds[r.Kind] = true
		if r.Kind == "rewritten_push_url" {
			rewrittenRemotes[r.Remote] = true
		}
		if strings.Contains(r.Message, "secret") {
			t.Fatalf("push risk leaked URL credential: %s", r.Message)
		}
	}
	for _, want := range []string{"push_default_matching", "mirror_remote", "wildcard_push_refspec", "multiple_push_urls", "rewritten_push_url", "existing_remote_archive"} {
		if !kinds[want] {
			t.Errorf("expected push risk kind %q, got %+v", want, risks)
		}
	}
	if !rewrittenRemotes["mirror2"] || !rewrittenRemotes["mirror3"] {
		t.Errorf("expected rewritten_push_url for both pushInsteadOf (mirror2) and insteadOf (mirror3), got %v", rewrittenRemotes)
	}

	// Verify ResolveRefStrict does not match sub-ref prefix and Status rejects symbolic archive ref.
	runGitTest(t, repoDir, env, "update-ref", "refs/heads/forge-history-extra", res1.TipOID)
	if oid, ok, err := st.ResolveRefStrict(ctx, "refs/heads/forge-histor"); err != nil || ok || oid != "" {
		t.Fatalf("ResolveRefStrict matched prefix: oid=%q ok=%t err=%v", oid, ok, err)
	}
	symRepo, symEnv := initSourceRepo(t)
	runGitTest(t, symRepo, symEnv, "symbolic-ref", archive.ArchiveRef, "refs/heads/main")
	stSym, err := Open(ctx, symRepo, OpenOptions{Env: symEnv})
	if err != nil {
		t.Fatal(err)
	}
	if rep, err := stSym.Status(ctx, ""); !errors.Is(err, ErrSymbolicRef) || rep.HasLocal {
		t.Fatalf("expected Status ErrSymbolicRef with HasLocal=false, got rep=%+v err=%v", rep, err)
	}
}

func mustRunStore(t *testing.T, ctx context.Context, st *Store, env []string, args ...string) []byte {
	t.Helper()
	out, err := st.run(ctx, env, nil, args...)
	if err != nil {
		t.Fatalf("store run %v: %v", args, err)
	}
	return out
}
