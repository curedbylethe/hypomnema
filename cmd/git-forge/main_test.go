package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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

	// Real `git forge archive` refuses cleanly once an archive exists.
	archOut, err := runCmd(t, repoDir, env, "git", "forge", "archive")
	if err == nil || !strings.Contains(archOut, "already exists") {
		t.Fatalf("expected non-zero existing-archive notice for archive, got err=%v out=%s", err, archOut)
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

func TestCLIArchiveSyncFullAndGuards(t *testing.T) {
	var mu sync.Mutex
	serverTime := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	visibility := "public"
	ownerID := "106576103"
	slug := "acme/widget"
	failIssues := false
	issue17Gone := false
	body := "hello"
	cBody := "comment"

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-GitHub-Api-Version-Selected", "2026-03-10")
		w.Header().Set("Date", serverTime.Format(http.TimeFormat))
		p := r.URL.Path
		switch {
		case p == "/repos/"+slug || p == "/repos/acme/widget":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1503558971, "full_name": slug,
				"owner":             map[string]any{"id": ownerID, "login": "acme", "type": "Organization"},
				"private":           visibility == "private",
				"visibility":        visibility,
				"has_issues":        true,
				"has_pull_requests": true,
			})
		case strings.HasSuffix(p, "/labels"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(p, "/milestones"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(p, "/issues/comments"):
			if r.URL.Query().Get("since") != "" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 201, "url": srv.URL + "/repos/" + slug + "/issues/comments/201",
				"html_url":  "https://github.com/" + slug + "/issues/17#issuecomment-201",
				"issue_url": srv.URL + "/repos/" + slug + "/issues/17",
				"user":      map[string]any{"id": 1, "login": "alice", "type": "User"},
				"body":      cBody, "created_at": "2026-12-18T10:05:00Z", "updated_at": "2026-12-18T10:05:00Z",
			}})
		case strings.HasSuffix(p, "/issues/17"):
			if issue17Gone {
				w.WriteHeader(http.StatusGone)
				_, _ = w.Write([]byte(`{"message":"deleted"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		case strings.HasSuffix(p, "/issues"):
			if failIssues {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
				return
			}
			if issue17Gone || r.URL.Query().Get("since") != "" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 9001, "number": 17, "url": srv.URL + "/repos/" + slug + "/issues/17",
				"html_url": "https://github.com/" + slug + "/issues/17",
				"title":    "Issue 17", "body": body, "state": "open",
				"user":      map[string]any{"id": 1, "login": "alice", "type": "User"},
				"assignees": []any{}, "labels": []any{}, "locked": false,
				"created_at": "2026-12-18T10:00:00Z", "updated_at": "2026-12-18T10:00:00Z", "comments": 1,
			}})
		case strings.HasSuffix(p, "/pulls/comments"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(p, "/pulls"):
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(fmt.Sprintf(`{"message":"unknown %s"}`, p)))
		}
	}))
	defer srv.Close()

	repoDir := t.TempDir()
	env := isolatedEnv(t, "")
	gitEnv := append(append([]string(nil), env...),
		"GIT_AUTHOR_NAME=Source", "GIT_AUTHOR_EMAIL=source@example.com",
		"GIT_COMMITTER_NAME=Source", "GIT_COMMITTER_EMAIL=source@example.com",
	)
	if out, err := runCmd(t, repoDir, gitEnv, "git", "init", "-b", "main"); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(t, repoDir, gitEnv, "git", "add", "README.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(t, repoDir, gitEnv, "git", "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(t, repoDir, gitEnv, "git", "remote", "add", "origin", "https://github.com/acme/widget.git"); err != nil {
		t.Fatal(err)
	}

	// Keep tests offline-clean with empty token env.
	t.Setenv("HYPOMNEMA_GITHUB_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")

	cfg := cliConfig{apiBaseURL: srv.URL}
	invoke := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := runWithConfig(args, cfg, &out, &errBuf)
		return code, out.String(), errBuf.String()
	}

	// sync on uninitialized archive fails.
	if code, _, errOut := invoke("sync", "--repo-dir", repoDir); code != 1 || !strings.Contains(errOut, "archive --acknowledge-disclosure") {
		t.Fatalf("expected uninitialized sync error, code=%d stderr=%s", code, errOut)
	}
	// archive without disclosure fails.
	if code, _, errOut := invoke("archive", "--repo-dir", repoDir); code != 1 || !strings.Contains(errOut, "acknowledge-disclosure") {
		t.Fatalf("expected disclosure error, code=%d stderr=%s", code, errOut)
	}
	// --repo mismatch blocked unless --allow-source-mismatch.
	if code, _, errOut := invoke("archive", "--repo-dir", repoDir, "--acknowledge-disclosure", "--repo", "other/repo"); code != 1 || !strings.Contains(errOut, "allow-source-mismatch") {
		t.Fatalf("expected source mismatch error, code=%d stderr=%s", code, errOut)
	}
	// Archive happy path.
	code, out, errOut := invoke("archive", "--repo-dir", repoDir, "--acknowledge-disclosure")
	if code != 0 || !strings.Contains(out, "Published ") {
		t.Fatalf("archive failed: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	// Re-running archive refuses cleanly.
	if code, _, errOut := invoke("archive", "--repo-dir", repoDir, "--acknowledge-disclosure"); code != 1 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("expected existing archive error, code=%d stderr=%s", code, errOut)
	}
	// Status and verify include API version and access context.
	if code, out, errOut := invoke("status", "--repo-dir", repoDir); code != 0 || !strings.Contains(out, "2026-03-10") || !strings.Contains(out, "anonymous") {
		t.Fatalf("status missing API/access metadata: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if code, out, errOut := invoke("verify", "--repo-dir", repoDir); code != 0 || !strings.Contains(out, "Integrity: PASS") || !strings.Contains(out, "2026-03-10") {
		t.Fatalf("verify failed: code=%d stdout=%s stderr=%s", code, out, errOut)
	}

	// Incremental sync advances checkpoint and shows freshness hint.
	mu.Lock()
	serverTime = serverTime.Add(10 * time.Minute)
	mu.Unlock()
	if code, out, errOut := invoke("sync", "--repo-dir", repoDir, "--json"); code != 0 || !strings.Contains(out, `"command": "sync"`) {
		t.Fatalf("incremental sync failed: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if code, out, _ := invoke("status", "--repo-dir", repoDir); code != 0 || !strings.Contains(out, "git forge sync --full") {
		t.Fatalf("expected freshness hint in status, code=%d stdout=%s", code, out)
	}

	// Explicit --overlap-seconds 0 is honored in the manifest instead of falling back to 300.
	mu.Lock()
	serverTime = serverTime.Add(time.Minute)
	mu.Unlock()
	if code, out, errOut := invoke("sync", "--repo-dir", repoDir, "--overlap-seconds", "0", "--json"); code != 0 || !strings.Contains(out, `"command": "sync"`) {
		t.Fatalf("zero-overlap sync failed: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if code, out, _ := invoke("inspect", "--repo-dir", repoDir, "file", "manifest.json"); code != 0 || !strings.Contains(out, `"overlap_seconds": 0`) {
		t.Fatalf("expected overlap_seconds 0 in manifest, code=%d stdout=%s", code, out)
	}

	// Failed sync (403 on issues) preserves prior tip.
	tipBefore, _ := runCmd(t, repoDir, gitEnv, "git", "rev-parse", "refs/heads/forge-history")
	mu.Lock()
	failIssues = true
	serverTime = serverTime.Add(5 * time.Minute)
	mu.Unlock()
	if code, _, errOut := invoke("sync", "--repo-dir", repoDir); code != 1 || !strings.Contains(errOut, "403") {
		t.Fatalf("expected 403 sync failure, code=%d stderr=%s", code, errOut)
	}
	tipAfter, _ := runCmd(t, repoDir, gitEnv, "git", "rev-parse", "refs/heads/forge-history")
	if tipBefore != tipAfter {
		t.Fatal("failed sync altered archive tip")
	}

	// Owner/visibility change requires --allow-owner-change.
	mu.Lock()
	failIssues = false
	visibility = "private"
	ownerID = "999999"
	serverTime = serverTime.Add(5 * time.Minute)
	mu.Unlock()
	if code, _, errOut := invoke("sync", "--repo-dir", repoDir); code != 1 || !strings.Contains(errOut, "reauthorization") {
		t.Fatalf("expected reauthorization error, code=%d stderr=%s", code, errOut)
	}

	// Full sync with --allow-owner-change and 410 deletion records unconfirmed while retaining issue #17.
	mu.Lock()
	issue17Gone = true
	mu.Unlock()
	if code, out, errOut := invoke("sync", "--full", "--allow-owner-change", "--repo-dir", repoDir); code != 0 || !strings.Contains(out, "deleted_410=1") || !strings.Contains(out, "Unconfirmed: 1") {
		t.Fatalf("sync --full failed: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if code, out, _ := invoke("status", "--repo-dir", repoDir); code != 0 || !strings.Contains(out, "provider_deleted_410") {
		t.Fatalf("status missing unconfirmed evidence: code=%d stdout=%s", code, out)
	}
}
