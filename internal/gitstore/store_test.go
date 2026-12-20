package gitstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

func TestExpectedParentOIDRemoteURLAndLoadSnapshot(t *testing.T) {
	ctx := context.Background()
	dir, env := initSourceRepo(t)
	st, err := Open(ctx, dir, OpenOptions{Env: env})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Uninitialized LoadSnapshot returns empty oid and nil snapshot.
	ref, oid, snap, err := st.LoadSnapshot(ctx, "")
	if err != nil || ref != "refs/heads/forge-history" || oid != "" || snap != nil {
		t.Fatalf("unexpected uninitialized LoadSnapshot: ref=%q oid=%q snap=%v err=%v", ref, oid, snap, err)
	}

	// Non-empty ExpectedParentOID fails closed when archive does not exist.
	stale := "1111111111111111111111111111111111111111"
	base := loadFixture(t, "v1_baseline")
	if _, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true, ExpectedParentOID: &stale}); !errors.Is(err, ErrConcurrentModification) {
		t.Fatalf("expected ErrConcurrentModification for missing archive with non-empty ExpectedParentOID, got %v", err)
	}

	// Empty ExpectedParentOID succeeds on first write.
	empty := ""
	res1, err := st.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true, ExpectedParentOID: &empty})
	if err != nil {
		t.Fatalf("Publish with empty ExpectedParentOID: %v", err)
	}

	// Empty ExpectedParentOID fails once local archive exists.
	inc := loadFixture(t, "v1_incremental")
	if _, err := st.Publish(ctx, inc, PublishOptions{ExpectedParentOID: &empty}); !errors.Is(err, ErrConcurrentModification) {
		t.Fatalf("expected ErrConcurrentModification when archive already exists, got %v", err)
	}

	// Matching ExpectedParentOID succeeds; stale ExpectedParentOID fails.
	res2, err := st.Publish(ctx, inc, PublishOptions{ExpectedParentOID: &res1.TipOID})
	if err != nil {
		t.Fatalf("Publish with matching ExpectedParentOID: %v", err)
	}
	if _, err := st.Publish(ctx, base, PublishOptions{ExpectedParentOID: &res1.TipOID}); !errors.Is(err, ErrConcurrentModification) {
		t.Fatalf("expected ErrConcurrentModification for moved tip, got %v", err)
	}

	// LoadSnapshot returns validated snapshot and status/verify include APIVersion and Access.
	ref, oid, loaded, err := st.LoadSnapshot(ctx, "")
	if err != nil {
		t.Fatalf("LoadSnapshot: %v", err)
	}
	if ref != "refs/heads/forge-history" || oid != res2.TipOID || loaded == nil {
		t.Fatalf("unexpected LoadSnapshot result: ref=%q oid=%q", ref, oid)
	}
	status, err := st.Status(ctx, "")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.APIVersion != loaded.Manifest.APIVersion || status.Access == nil || status.Access.Class != loaded.Manifest.Access.Class {
		t.Fatalf("Status missing API/Access metadata: %+v", status)
	}
	ver, err := st.Verify(ctx, "")
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if ver.Origin == nil || ver.Origin.RepositoryID != loaded.Manifest.Origin.RepositoryID || ver.APIVersion != loaded.Manifest.APIVersion || ver.Access == nil {
		t.Fatalf("Verify missing Origin/API/Access metadata: %+v", ver)
	}

	// Empty ExpectedParentOID also fails when only a remote-tracking archive exists.
	remoteDir, remoteEnv := initSourceRepo(t)
	runGitTest(t, remoteDir, remoteEnv, "fetch", dir, "refs/heads/forge-history:refs/remotes/origin/forge-history")
	remoteSt, err := Open(ctx, remoteDir, OpenOptions{Env: remoteEnv})
	if err != nil {
		t.Fatalf("Open remote repo: %v", err)
	}
	if _, err := remoteSt.Publish(ctx, inc, PublishOptions{ExpectedParentOID: &empty}); !errors.Is(err, ErrConcurrentModification) {
		t.Fatalf("expected ErrConcurrentModification for remote-only archive with empty ExpectedParentOID, got %v", err)
	}
	if rRef, rOID, rSnap, err := remoteSt.LoadSnapshot(ctx, ""); err != nil || rRef != "refs/remotes/origin/forge-history" || rOID != res2.TipOID || rSnap == nil {
		t.Fatalf("LoadSnapshot remote-only failed: ref=%q oid=%q err=%v", rRef, rOID, err)
	}

	// RemoteURL: single URL, missing remote, ambiguous multi-URL.
	runGitTest(t, dir, env, "remote", "add", "origin", "https://github.com/acme/widget.git")
	gotURL, err := st.RemoteURL(ctx, "origin")
	if err != nil || gotURL != "https://github.com/acme/widget.git" {
		t.Fatalf("RemoteURL origin: got %q, err=%v", gotURL, err)
	}
	if _, err := st.RemoteURL(ctx, "missing"); err == nil {
		t.Fatal("expected error for missing remote")
	}
	if _, err := st.RemoteURL(ctx, "--push"); err == nil {
		t.Fatal("expected flag-like remote name to fail closed")
	}
	runGitTest(t, dir, env, "config", "--add", "remote.origin.url", "https://github.com/acme/other.git")
	if _, err := st.RemoteURL(ctx, "origin"); err == nil {
		t.Fatal("expected error for ambiguous multiple fetch URLs")
	}
}

func TestPushRiskHardeningAndFlagLikeRemote(t *testing.T) {
	ctx := context.Background()
	dir, env := initSourceRepo(t)
	st, err := Open(ctx, dir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, env, "remote", "add", "origin", "https://github.com/acme/widget.git")
	// Flag-like remote name must not be interpreted as a flag by getRemoteURLs.
	fetchURL := "https://github.com/acme/flag-fetch.git"
	pushURL := "https://github.com/acme/flag-push.git"
	runGitTest(t, dir, env, "config", "remote.--push.url", fetchURL)
	runGitTest(t, dir, env, "config", "remote.--push.pushurl", pushURL)
	if urls := getRemoteURLs(ctx, st, "--push", false); len(urls) != 1 || urls[0] != fetchURL {
		t.Fatalf("expected fetch URL for flag-like remote --push, got %v", urls)
	}
	if urls := getRemoteURLs(ctx, st, "--push", true); len(urls) != 1 || urls[0] != pushURL {
		t.Fatalf("expected push URL for flag-like remote --push, got %v", urls)
	}

	// Negative refspec and unrelated branch name must not trigger wildcard or explicit archive warnings.
	runGitTest(t, dir, env, "config", "--add", "remote.origin.push", "^refs/heads/forge-history")
	runGitTest(t, dir, env, "config", "--add", "remote.origin.push", "refs/heads/forge-history-dev:refs/heads/forge-history-dev")
	for _, r := range st.InspectPushRisks(ctx) {
		if r.Kind == "wildcard_push_refspec" || r.Kind == "explicit_archive_push_refspec" {
			t.Fatalf("unrelated or negative refspec wrongly flagged: %+v", r)
		}
	}

	// Explicit archive push refspec and branch.forge-history tracking config must emit warnings.
	runGitTest(t, dir, env, "config", "--add", "remote.origin.push", "refs/heads/forge-history:refs/heads/forge-history")
	runGitTest(t, dir, env, "config", "branch.forge-history.remote", "origin")
	runGitTest(t, dir, env, "config", "branch.forge-history.pushRemote", "origin")
	kinds := map[string]int{}
	for _, r := range st.InspectPushRisks(ctx) {
		kinds[r.Kind]++
	}
	if kinds["explicit_archive_push_refspec"] != 1 {
		t.Fatalf("expected explicit_archive_push_refspec warning, got %+v", kinds)
	}
	if kinds["archive_tracking_configured"] != 2 {
		t.Fatalf("expected 2 archive_tracking_configured warnings, got %+v", kinds)
	}

	// Branch tracking push risk must still be detected in repos with no named remotes.
	noRemDir, noRemEnv := initSourceRepo(t)
	stNoRem, err := Open(ctx, noRemDir, OpenOptions{Env: noRemEnv})
	if err != nil {
		t.Fatal(err)
	}
	runGitTest(t, noRemDir, noRemEnv, "config", "branch.forge-history.pushRemote", "https://example.com/archive.git")
	foundNoRem := false
	for _, r := range stNoRem.InspectPushRisks(ctx) {
		if r.Kind == "archive_tracking_configured" {
			foundNoRem = true
		}
	}
	if !foundNoRem {
		t.Fatal("expected archive_tracking_configured warning even without named remotes")
	}
}

func TestRefspecTargetsArchiveAcceptedForms(t *testing.T) {
	cases := []struct {
		spec string
		want bool
	}{
		{"forge-history", true},
		{"refs/heads/forge-history", true},
		{"heads/forge-history", true},
		{"+forge-history", true},
		{"+heads/forge-history", true},
		{"heads/forge-history:refs/heads/forge-history", true},
		{"+heads/forge-history:refs/heads/forge-history", true},
		{"refs/heads/main:refs/heads/forge-history", true},
		{"refs/heads/main:forge-history", true},
		{"refs/heads/forge-history-dev:refs/heads/forge-history-dev", false},
		{"refs/heads/main:heads/forge-history", false},
		{"^refs/heads/forge-history", false},
		{"main", false},
	}
	for _, tc := range cases {
		if got := refspecTargetsArchive(tc.spec, archive.ArchiveBranch); got != tc.want {
			t.Errorf("refspecTargetsArchive(%q) = %t, want %t", tc.spec, got, tc.want)
		}
	}
}

func TestWindowsEnvNormalization(t *testing.T) {
	ctx := context.Background()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// Case-insensitive forbidden variable on Windows must fail closed.
	if err := validateInheritedEnvForOS(ctx, []string{"git_dir=C:\\evil", "Path=C:\\Windows\\System32"}, gitBin, "windows"); !errors.Is(err, ErrHostileEnvironment) {
		t.Fatalf("expected ErrHostileEnvironment for lowercase git_dir on windows, got %v", err)
	}
	// Case-insensitive allowlist preserves Windows essentials and strips secrets.
	kept := allowlistedEnvForOS([]string{
		"Path=C:\\Windows",
		"UserProfile=C:\\Users\\alice",
		"Temp=C:\\Temp",
		"ComSpec=C:\\Windows\\System32\\cmd.exe",
		"GITHUB_TOKEN=secret",
		"GIT_OBJECT_DIRECTORY=C:\\evil",
	}, "windows")
	joined := strings.Join(kept, "\n")
	for _, want := range []string{"Path=", "UserProfile=", "Temp=", "ComSpec="} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %s preserved on windows, got %q", want, joined)
		}
	}
	for _, forbid := range []string{"GITHUB_TOKEN", "GIT_OBJECT_DIRECTORY"} {
		if strings.Contains(joined, forbid) {
			t.Fatalf("expected %s stripped on windows, got %q", forbid, joined)
		}
	}
}

func TestListItemsNumericOrderAndStatusRemotesDiverged(t *testing.T) {
	ctx := context.Background()
	dir, env := initSourceRepo(t)
	st, err := Open(ctx, dir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}

	snap := loadFixture(t, "v1_baseline")
	iss2 := snap.Issues[0]
	iss2.ID = "10002"
	iss2.Number = 2
	iss2.Title = "Second"
	iss10 := snap.Issues[0]
	iss10.ID = "10010"
	iss10.Number = 10
	iss10.Title = "Tenth"
	snap.Issues = []archive.Issue{iss10, iss2, snap.Issues[0]}
	cov := snap.Manifest.Coverage["issues"]
	cov.Stored = 3
	snap.Manifest.Coverage["issues"] = cov

	pr2 := snap.PullRequests[0]
	pr2.ID = "20003"
	pr2.Provider.IssueID = "30003"
	pr2.Number = 3
	pr2.Title = "PR Three"
	pr2.Provider.Patch = nil
	pr10 := snap.PullRequests[0]
	pr10.ID = "20011"
	pr10.Provider.IssueID = "30011"
	pr10.Number = 11
	pr10.Title = "PR Eleven"
	pr10.Provider.Patch = nil
	snap.PullRequests = []archive.PullRequest{pr10, pr2, snap.PullRequests[0]}
	pCov := snap.Manifest.Coverage["pulls"]
	pCov.Stored = 3
	snap.Manifest.Coverage["pulls"] = pCov

	if _, err := st.Publish(ctx, snap, PublishOptions{AcknowledgeDisclosure: true}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	items, err := st.ListItems(ctx, "")
	if err != nil {
		t.Fatalf("ListItems: %v", err)
	}
	wantPrefixes := []string{"issue #2 ", "issue #10 ", "issue #17 ", "pr    #3 ", "pr    #11 ", "pr    #42 "}
	if len(items) != len(wantPrefixes) {
		t.Fatalf("ListItems len=%d, want %d: %v", len(items), len(wantPrefixes), items)
	}
	for i, p := range wantPrefixes {
		if !strings.HasPrefix(items[i], p) {
			t.Fatalf("items[%d] = %q, want prefix %q (all=%v)", i, items[i], p, items)
		}
	}

	// Verify Status surfaces excluded families, unconfirmed reason counts, and remotes_diverged without failing.
	vrep, err := st.Verify(ctx, "")
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if vrep.Run == nil || vrep.ExcludedFamilies["patches"] != "metadata_only_profile" {
		t.Fatalf("unexpected VerifyReport metadata: %+v", vrep)
	}

	divDir, divEnv := initSourceRepo(t)
	stDiv, err := Open(ctx, divDir, OpenOptions{Env: divEnv})
	if err != nil {
		t.Fatal(err)
	}
	sA := cloneSnapshotWithLabelName(t, loadFixture(t, "v1_baseline"), "branch-a")
	sB := cloneSnapshotWithLabelName(t, loadFixture(t, "v1_baseline"), "branch-b")
	treeA, err := archive.RenderTree(sA)
	if err != nil {
		t.Fatal(err)
	}
	treeB, err := archive.RenderTree(sB)
	if err != nil {
		t.Fatal(err)
	}
	tsA, err := stDiv.BuildTreeIncremental(ctx, "", treeA)
	if err != nil {
		t.Fatal(err)
	}
	tsB, err := stDiv.BuildTreeIncremental(ctx, "", treeB)
	if err != nil {
		t.Fatal(err)
	}
	oidA := strings.TrimSpace(string(mustRunStore(t, ctx, stDiv, WithArchiveIdentity(stDiv.BaseEnv, "2026-12-19T10:00:00Z"),
		"commit-tree", tsA.TreeOID, "-m", "root a")))
	oidB := strings.TrimSpace(string(mustRunStore(t, ctx, stDiv, WithArchiveIdentity(stDiv.BaseEnv, "2026-12-19T10:05:00Z"),
		"commit-tree", tsB.TreeOID, "-m", "root b")))
	runGitTest(t, divDir, divEnv, "update-ref", "refs/remotes/origin/forge-history", oidA)
	runGitTest(t, divDir, divEnv, "update-ref", "refs/remotes/backup/forge-history", oidB)

	srep, err := stDiv.Status(ctx, "")
	if err != nil {
		t.Fatalf("Status on diverged remotes returned error: %v", err)
	}
	if srep.SyncState != "remotes_diverged" || len(srep.RemoteArchives) != 2 {
		t.Fatalf("expected remotes_diverged with 2 candidates, got %+v", srep)
	}
	vrepDiv, err := stDiv.Verify(ctx, "")
	if err != nil {
		t.Fatalf("Verify on diverged remotes returned error: %v", err)
	}
	if vrepDiv.SyncState != "remotes_diverged" || len(vrepDiv.IntegrityErrors) != 0 {
		t.Fatalf("expected remotes_diverged without integrity errors, got %+v", vrepDiv)
	}
}

func TestNamedArchivePublicationGuards(t *testing.T) {
	ctx := context.Background()
	dir, env := initSourceRepo(t)
	git := func(args ...string) string {
		t.Helper()
		return runGitTest(t, dir, env, args...)
	}
	open := func(name string) *Store {
		t.Helper()
		s, err := Open(ctx, dir, OpenOptions{Env: env, ArchiveName: name})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	old, named := open(""), open("mirror")
	base := loadFixture(t, "v1_baseline")
	oldPub, err := old.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}
	base.Manifest.Origin.RepositoryID = "56789"
	root, err := named.Publish(ctx, base, PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}
	ref := named.ArchiveRef()
	archiveOnly := filepath.Join(t.TempDir(), "archive-only")
	git("clone", "--single-branch", "--branch", "forge-history-mirror", dir, archiveOnly)
	reader, err := Open(ctx, archiveOnly, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if report, err := reader.Verify(ctx, ref); err != nil || !report.IntegrityOK {
		t.Fatalf("verify named archive checkout: %+v, %v", report, err)
	}

	update := cloneSnapshotWithLabelName(t, base, "mirror update")
	assertTips := func(want string) {
		t.Helper()
		if got := git("rev-parse", ref); got != want {
			t.Fatalf("%s = %s, want %s", ref, got, want)
		}
		if got := git("rev-parse", archive.ArchiveRef); got != oldPub.TipOID {
			t.Fatalf("default archive moved from %s to %s", oldPub.TipOID, got)
		}
	}
	reject := func(ctx context.Context, opts PublishOptions, want error, tip string) {
		t.Helper()
		if _, err := named.Publish(ctx, update, opts); !errors.Is(err, want) {
			t.Fatalf("expected %v, got %v", want, err)
		}
		assertTips(tip)
	}

	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	reject(canceled, PublishOptions{AfterPrepareHook: func(context.Context, *exec.Cmd, io.WriteCloser) error {
		cancel()
		return nil
	}}, context.Canceled, root.TipOID)

	hookPath := filepath.Join(named.CommonDir, "hooks", "reference-transaction")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	reject(ctx, PublishOptions{}, ErrHookRejected, root.TipOID)
	if err := os.Remove(hookPath); err != nil {
		t.Fatal(err)
	}

	worktree := filepath.Join(t.TempDir(), "mirror")
	git("worktree", "add", worktree, "forge-history-mirror")
	reject(ctx, PublishOptions{}, ErrBranchCheckedOut, root.TipOID)
	git("worktree", "remove", worktree)

	git("remote", "add", "team/backup", "https://example.invalid/backup")
	const trackingRef = "refs/remotes/team/backup/forge-history-mirror"
	git("symbolic-ref", trackingRef, "refs/heads/missing")
	reject(ctx, PublishOptions{}, ErrSymbolicRef, root.TipOID)
	git("symbolic-ref", "--delete", trackingRef)
	git("symbolic-ref", "refs/remotes/team/backup/forge-history", "refs/heads/missing")

	advanced, err := named.Publish(ctx, update, PublishOptions{ExpectedParentOID: &root.TipOID})
	if err != nil || !advanced.Changed || advanced.ParentOID != root.TipOID {
		t.Fatalf("selected publish: %+v, %v", advanced, err)
	}
	reject(ctx, PublishOptions{ExpectedParentOID: &root.TipOID}, ErrConcurrentModification, advanced.TipOID)

	git("update-ref", trackingRef, oldPub.TipOID)
	reject(ctx, PublishOptions{}, ErrDivergedHistory, advanced.TipOID)
	git("update-ref", trackingRef, advanced.TipOID)
	git("update-ref", ref, root.TipOID)
	reject(ctx, PublishOptions{}, ErrLocalBehindRemote, root.TipOID)
	git("update-ref", "-d", ref)

	continued, err := named.Publish(ctx, update, PublishOptions{ExpectedParentOID: &advanced.TipOID})
	if err != nil || continued.SeededFromRemote != trackingRef || continued.Initialized {
		t.Fatalf("selected tracking continuation: %+v, %v", continued, err)
	}
	assertTips(advanced.TipOID)

	git("update-ref", "-d", ref)
	git("symbolic-ref", ref, archive.ArchiveRef)
	reject(ctx, PublishOptions{}, ErrSymbolicRef, oldPub.TipOID)
	git("symbolic-ref", "--delete", ref)
	source := git("rev-parse", "HEAD")
	git("update-ref", ref, source)
	reject(ctx, PublishOptions{}, ErrUnrelatedBranch, source)
}
