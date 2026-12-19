package github

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

// TestLiveGitHubBoundedValidation exercises M2 baseline collection, M3 quiet incremental sync,
// and full reconciliation against curedbylethe/hypomnema in a disposable temp repository.
// It skips unless HYPOMNEMA_LIVE_GITHUB_TEST=1 is set so the offline gate stays deterministic.
func TestLiveGitHubBoundedValidation(t *testing.T) {
	if os.Getenv("HYPOMNEMA_LIVE_GITHUB_TEST") != "1" {
		t.Skip("set HYPOMNEMA_LIVE_GITHUB_TEST=1 to run bounded live GitHub REST validation")
	}

	tok, tokSource, err := ResolveToken("", os.Getenv)
	if err != nil {
		t.Fatalf("ResolveToken: %v", err)
	}
	t.Logf("auth source: %s", tokSource)

	slug := os.Getenv("HYPOMNEMA_LIVE_REPO")
	if slug == "" {
		slug = "curedbylethe/hypomnema"
	}

	ctx := context.Background()
	dir := t.TempDir()
	home := t.TempDir()
	gitEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1",
	}
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = gitEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	runGit("init", "-q", "-b", "main", "--template=")
	runGit("config", "user.name", "Hypomnema Live Test")
	runGit("config", "user.email", "live-test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("live-test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-q", "-m", "init")

	storeEnv := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
	st, err := gitstore.Open(ctx, dir, gitstore.OpenOptions{Env: storeEnv})
	if err != nil {
		t.Fatalf("gitstore.Open: %v", err)
	}

	newClient := func() *Client {
		c, err := NewClient(ClientOptions{Token: tok})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		return c
	}

	// 1. Baseline archive.
	baseClient := newClient()
	baseRes, err := CollectBaseline(ctx, baseClient, RunOptions{RepoSlug: slug})
	if err != nil {
		t.Fatalf("CollectBaseline(%s): %v", slug, err)
	}
	empty := ""
	pub1, err := st.Publish(ctx, baseRes.Snapshot, gitstore.PublishOptions{AcknowledgeDisclosure: true, ExpectedParentOID: &empty})
	if err != nil {
		t.Fatalf("Publish baseline: %v", err)
	}
	ver1, err := st.Verify(ctx, "")
	if err != nil {
		t.Fatalf("Verify baseline: %v", err)
	}
	t.Logf("BASELINE repo=%s api_selected=%s requests=%d by_family=%v remaining=%v issues=%d pulls=%d ic=%d reviews=%d rc=%d labels=%d milestones=%d verify_ok=%t",
		slug, baseRes.Stats.SelectedAPIVersion, baseRes.Stats.TotalRequests, baseRes.Stats.ByFamily,
		ptrIntVal(baseRes.Stats.LastRateLimitRemaining),
		len(baseRes.Snapshot.Issues), len(baseRes.Snapshot.PullRequests),
		len(baseRes.Snapshot.IssueComments), len(baseRes.Snapshot.Reviews),
		len(baseRes.Snapshot.ReviewComments), len(baseRes.Snapshot.Labels),
		len(baseRes.Snapshot.Milestones), ver1.IntegrityOK)

	// 2. Incremental sync.
	_, oid1, loaded1, err := st.LoadSnapshot(ctx, "")
	if err != nil {
		t.Fatalf("LoadSnapshot: %v", err)
	}
	incRes, err := Sync(ctx, newClient(), loaded1, RunOptions{RepoSlug: slug})
	if err != nil {
		t.Fatalf("incremental Sync(%s): %v", slug, err)
	}
	pub2, err := st.Publish(ctx, incRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid1})
	if err != nil {
		t.Fatalf("Publish incremental: %v", err)
	}
	t.Logf("INCREMENTAL requests=%d by_family=%v remaining=%v affected_prs=%v changed=%t tip=%s",
		incRes.Stats.TotalRequests, incRes.Stats.ByFamily,
		ptrIntVal(incRes.Stats.LastRateLimitRemaining), incRes.AffectedPRs, pub2.Changed, pub2.TipOID)

	// 3. Full reconciliation.
	_, oid2, loaded2, err := st.LoadSnapshot(ctx, "")
	if err != nil {
		t.Fatalf("LoadSnapshot 2: %v", err)
	}
	fullRes, err := Sync(ctx, newClient(), loaded2, RunOptions{RepoSlug: slug, Full: true})
	if err != nil {
		t.Fatalf("full Sync(%s): %v", slug, err)
	}
	if _, err := st.Publish(ctx, fullRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid2}); err != nil {
		t.Fatalf("Publish full: %v", err)
	}
	ver2, err := st.Verify(ctx, "")
	if err != nil {
		t.Fatalf("Verify full: %v", err)
	}
	t.Logf("FULL_RECONCILE requests=%d by_family=%v remaining=%v unconfirmed=%d verify_ok=%t tip1=%s tip2=%s",
		fullRes.Stats.TotalRequests, fullRes.Stats.ByFamily,
		ptrIntVal(fullRes.Stats.LastRateLimitRemaining), len(fullRes.Snapshot.Manifest.Unconfirmed),
		ver2.IntegrityOK, pub1.TipOID, pub2.TipOID)
}

func ptrIntVal(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
