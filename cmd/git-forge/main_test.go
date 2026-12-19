package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func isolatedEnv(t *testing.T, extraPATH string) []string {
	t.Helper()
	pathVal := os.Getenv("PATH")
	if extraPATH != "" {
		pathVal = extraPATH + string(os.PathListSeparator) + pathVal
	}
	return []string{
		"PATH=" + pathVal,
		"HOME=" + t.TempDir(),
		"TMPDIR=" + t.TempDir(),
		"LANG=C",
	}
}

func runCmd(t *testing.T, dir string, env []string, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestGitForgeCLIDispatchAndOfflineWorkflow(t *testing.T) {
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "git-forge")
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

	env := isolatedEnv(t, binDir)
	repoDir := t.TempDir()

	// Initialize source repo with one commit.
	gitEnv := append(append([]string(nil), env...),
		"GIT_AUTHOR_NAME=Source", "GIT_AUTHOR_EMAIL=source@example.com",
		"GIT_COMMITTER_NAME=Source", "GIT_COMMITTER_EMAIL=source@example.com",
	)
	if out, err := runCmd(t, repoDir, gitEnv, "git", "init", "-b", "main"); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("source\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runCmd(t, repoDir, gitEnv, "git", "add", "README.md"); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if out, err := runCmd(t, repoDir, gitEnv, "git", "commit", "-m", "init"); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}

	// Verify real `git forge --version` dispatch (exercises GIT_EXEC_PATH allowlist check).
	verOut, err := runCmd(t, repoDir, env, "git", "forge", "--version")
	if err != nil || !strings.Contains(verOut, "hypomnema git-forge") {
		t.Fatalf("git forge --version failed: err=%v out=%s", err, verOut)
	}

	baseFixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_baseline"))
	if err != nil {
		t.Fatal(err)
	}
	incFixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_incremental"))
	if err != nil {
		t.Fatal(err)
	}

	// First import without disclosure acknowledgment must fail non-zero.
	if _, err := runCmd(t, repoDir, env, "git", "forge", "snapshot", "import", "--from", baseFixture); err == nil {
		t.Fatalf("expected non-zero exit without --acknowledge-disclosure")
	}

	// First import with disclosure acknowledgment succeeds.
	if out, err := runCmd(t, repoDir, env, "git", "forge", "snapshot", "import", "--from", baseFixture, "--acknowledge-disclosure"); err != nil {
		t.Fatalf("snapshot import baseline failed: %v\n%s", err, out)
	}

	// Follow-up incremental import succeeds without repeating disclosure flag.
	if out, err := runCmd(t, repoDir, env, "git", "forge", "snapshot", "import", "--from", incFixture); err != nil {
		t.Fatalf("snapshot import incremental failed: %v\n%s", err, out)
	}

	statusOut, err := runCmd(t, repoDir, env, "git", "forge", "status")
	if err != nil || !strings.Contains(statusOut, "acme/widget") || !strings.Contains(statusOut, "Unconfirmed: 1") {
		t.Fatalf("status failed: err=%v out=%s", err, statusOut)
	}

	verifyOut, err := runCmd(t, repoDir, env, "git", "forge", "verify")
	if err != nil || !strings.Contains(verifyOut, "Integrity: PASS") || !strings.Contains(verifyOut, "Coverage / Completeness") {
		t.Fatalf("verify failed: err=%v out=%s", err, verifyOut)
	}

	listOut, err := runCmd(t, repoDir, env, "git", "forge", "inspect", "list")
	if err != nil || !strings.Contains(listOut, "issue #17") || !strings.Contains(listOut, "pr    #42") {
		t.Fatalf("inspect list failed: err=%v out=%s", err, listOut)
	}

	issueMD, err := runCmd(t, repoDir, env, "git", "forge", "inspect", "issue", "17")
	if err != nil || !strings.Contains(issueMD, "Reproduced on macOS arm64.") {
		t.Fatalf("inspect issue 17 failed: err=%v out=%s", err, issueMD)
	}

	prJSON, err := runCmd(t, repoDir, env, "git", "forge", "inspect", "--json", "pr", "42")
	if err != nil || !strings.Contains(prJSON, `"issue_id": "8728581234567890123"`) {
		t.Fatalf("inspect pr 42 --json failed: err=%v out=%s", err, prJSON)
	}

	manifestOut, err := runCmd(t, repoDir, env, "git", "forge", "inspect", "file", "manifest.json")
	if err != nil || !strings.Contains(manifestOut, `"format_version": 1`) {
		t.Fatalf("inspect file manifest.json failed: err=%v out=%s", err, manifestOut)
	}

	// M2 placeholder returns non-zero with honest guidance.
	archOut, err := runCmd(t, repoDir, env, "git", "forge", "archive")
	if err == nil || !strings.Contains(archOut, "M2") {
		t.Fatalf("expected non-zero M2 notice for archive, got err=%v out=%s", err, archOut)
	}

	// Removing an archive blob must cause verify to exit non-zero.
	blobOIDOut, err := runCmd(t, repoDir, env, "git", "rev-parse", "refs/heads/forge-history:labels/311.json")
	if err != nil {
		t.Fatalf("rev-parse blob failed: %v\n%s", err, blobOIDOut)
	}
	blobOID := strings.TrimSpace(blobOIDOut)
	if err := os.Remove(filepath.Join(repoDir, ".git", "objects", blobOID[:2], blobOID[2:])); err != nil {
		t.Fatal(err)
	}
	badVerifyOut, err := runCmd(t, repoDir, env, "git", "forge", "verify")
	if err == nil || !strings.Contains(badVerifyOut, "Integrity: FAIL") {
		t.Fatalf("expected verify failure on missing blob, got err=%v out=%s", err, badVerifyOut)
	}
}
