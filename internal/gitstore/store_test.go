package gitstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

func testEnv(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + t.TempDir(),
		"LANG=C",
	}
}

func runGitTest(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(append([]string(nil), env...),
		"GIT_AUTHOR_NAME=Source User",
		"GIT_AUTHOR_EMAIL=source@example.com",
		"GIT_COMMITTER_NAME=Source User",
		"GIT_COMMITTER_EMAIL=source@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initSourceRepo(t *testing.T) (string, []string) {
	t.Helper()
	env := testEnv(t)
	dir := t.TempDir()
	runGitTest(t, dir, env, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, env, "add", "app.txt")
	runGitTest(t, dir, env, "commit", "-m", "initial source commit")
	return dir, env
}

func loadFixture(t *testing.T, name string) *archive.Snapshot {
	t.Helper()
	p := filepath.Join("..", "archive", "testdata", name)
	s, err := archive.LoadFixtureDir(p)
	if err != nil {
		t.Fatalf("LoadFixtureDir(%s): %v", p, err)
	}
	return s
}

func fileHash(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestStoreLifecycleSubtreeReuseAndInspect(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	base := loadFixture(t, "v1_baseline")
	// Must require explicit disclosure acknowledgment before creating root.
	if _, err := st.Publish(ctx, base, PublishOptions{}); !errors.Is(err, ErrDisclosureNotAcknowledged) {
		t.Fatalf("expected ErrDisclosureNotAcknowledged, got %v", err)
	}

	res1, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatalf("Publish baseline: %v", err)
	}
	if !res1.Initialized || !res1.Changed || res1.ParentOID != "" {
		t.Fatalf("unexpected baseline result: %+v", res1)
	}

	// Re-publishing identical snapshot must be a no-op with zero new commit.
	resNoop, err := st.Publish(ctx, base, PublishOptions{})
	if err != nil {
		t.Fatalf("Publish noop: %v", err)
	}
	if resNoop.Changed || resNoop.TipOID != res1.TipOID {
		t.Fatalf("expected no-op on identical tree, got %+v", resNoop)
	}

	// Incremental update must reuse unchanged subtrees (e.g. milestones, schemas, issues/17/comments, pulls/42/reviews).
	inc := loadFixture(t, "v1_incremental")
	res2, err := st.Publish(ctx, inc, PublishOptions{})
	if err != nil {
		t.Fatalf("Publish incremental: %v", err)
	}
	if !res2.Changed || res2.ParentOID != res1.TipOID {
		t.Fatalf("unexpected incremental result: %+v", res2)
	}
	if res2.SubtreesReused == 0 {
		t.Fatalf("expected incremental subtree reuse > 0, got %+v", res2)
	}

	status, err := st.Status(ctx, "")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.SyncState != "local_only" || status.LocalTip != res2.TipOID || len(status.Unconfirmed) != 1 {
		t.Fatalf("unexpected status: %+v", status)
	}

	vrep, err := st.Verify(ctx, "")
	if err != nil || !vrep.IntegrityOK || vrep.CommitCount != 2 || vrep.RootOID != res1.TipOID {
		t.Fatalf("Verify failed: rep=%+v err=%v", vrep, err)
	}

	items, err := st.ListItems(ctx, "")
	if err != nil || len(items) != 2 {
		t.Fatalf("ListItems: items=%v err=%v", items, err)
	}
	rawMD, err := st.ReadFile(ctx, "", "pulls/42/README.md")
	if err != nil || !strings.Contains(string(rawMD), "Verified merged fix in staging.") {
		t.Fatalf("ReadFile pulls/42/README.md: err=%v len=%d", err, len(rawMD))
	}
}

func TestStoreOriginMismatchReauthAndAdditiveFieldLoss(t *testing.T) {
	ctx := context.Background()
	repoDir, env := initSourceRepo(t)
	st, err := Open(ctx, repoDir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}

	base := loadFixture(t, "v1_baseline")
	base.Labels[0].Extra = map[string]json.RawMessage{"x_future": json.RawMessage(`"keep-me"`)}
	if _, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true}); err != nil {
		t.Fatal(err)
	}

	// Dropping additive unknown field must fail closed.
	dropped := loadFixture(t, "v1_incremental")
	if _, err := st.Publish(ctx, dropped, PublishOptions{}); !errors.Is(err, archive.ErrAdditiveFieldLoss) {
		t.Fatalf("expected ErrAdditiveFieldLoss, got %v", err)
	}

	// Origin repository_id mismatch must fail.
	mismatch := loadFixture(t, "v1_incremental")
	mismatch.Labels[0].Extra = map[string]json.RawMessage{"x_future": json.RawMessage(`"keep-me"`)}
	mismatch.Manifest.Origin.RepositoryID = "9999999999999999999"
	if _, err := st.Publish(ctx, mismatch, PublishOptions{}); !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("expected ErrOriginMismatch, got %v", err)
	}

	// Visibility change pauses for explicit reauthorization.
	visChange := loadFixture(t, "v1_incremental")
	visChange.Labels[0].Extra = map[string]json.RawMessage{"x_future": json.RawMessage(`"keep-me"`)}
	visChange.Manifest.Origin.Visibility = "private"
	if _, err := st.Publish(ctx, visChange, PublishOptions{}); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("expected ErrReauthorizationRequired, got %v", err)
	}
	if _, err := st.Publish(ctx, visChange, PublishOptions{AllowOwnerOrVisibilityChange: true}); err != nil {
		t.Fatalf("expected visibility change to succeed with explicit reauthorization, got %v", err)
	}
}

func TestLoadSubtreeMapSingleRecursiveList(t *testing.T) {
	ctx := context.Background()
	dir, env := initSourceRepo(t)
	for _, rel := range []string{"a/f", "a/b/g"} {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(rel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitTest(t, dir, env, "add", ".")
	runGitTest(t, dir, env, "commit", "-m", "nested dirs")
	treeOID := runGitTest(t, dir, env, "rev-parse", "HEAD^{tree}")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	callLog := filepath.Join(t.TempDir(), "ls-tree.log")
	wrapper := filepath.Join(t.TempDir(), "git-wrapper.sh")
	script := fmt.Sprintf("#!/bin/sh\nfor a in \"$@\"; do\n  if [ \"$a\" = \"ls-tree\" ]; then\n    printf '%%s\\n' \"$*\" >> %q\n    break\n  fi\ndone\nexec %q \"$@\"\n", callLog, realGit)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := Open(ctx, dir, OpenOptions{Env: env, GitBin: wrapper})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	parentTrees := make(map[string]map[string]TreeEntry)
	if err := st.loadSubtreeMap(ctx, treeOID, parentTrees); err != nil {
		t.Fatalf("loadSubtreeMap: %v", err)
	}
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(calls)), "\n"); len(lines) != 1 || !strings.Contains(lines[0], "ls-tree -r -t -z") {
		t.Fatalf("expected one recursive ls-tree call, got %q", string(calls))
	}
	if e := parentTrees[""]["a"]; e.Name != "a" || e.Type != "tree" || e.Mode != "040000" {
		t.Fatalf("root tree entry mismatch: %+v", e)
	}
	if e := parentTrees["a"]["b"]; e.Name != "b" || e.Type != "tree" {
		t.Fatalf("nested tree entry mismatch: %+v", e)
	}
	if e := parentTrees["a"]["f"]; e.Name != "f" || e.Type != "blob" {
		t.Fatalf("nested blob entry mismatch: %+v", e)
	}
	if e := parentTrees["a/b"]["g"]; e.Name != "g" || e.Type != "blob" {
		t.Fatalf("deep blob entry mismatch: %+v", e)
	}
}
