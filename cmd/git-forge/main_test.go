package main

import (
	"bytes"
	"context"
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

	"github.com/curedbylethe/hypomnema/internal/github"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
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
	if err != nil || !strings.Contains(verifyOut, "Integrity: PASS") || !strings.Contains(verifyOut, "Freshness & Coverage") {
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
	if code, out, _ := invoke("status", "--repo-dir", repoDir); code != 0 || !strings.Contains(out, "run a full sync with the archive and source selections") {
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

func TestCLIHelpFlagsDisclosureAndHints(t *testing.T) {
	// Help subcommand and -h/--help return 0 and write to stdout.
	for _, args := range [][]string{
		{"help"},
		{"help", "archive"},
		{"help", "sync"},
		{"help", "status"},
		{"help", "verify"},
		{"help", "inspect"},
		{"help", "snapshot"},
		{"help", "version"},
		{"help", "--help"},
		{"help", "-h"},
		{"archive", "--help"},
		{"sync", "-h"},
		{"status", "--help"},
		{"verify", "--help"},
		{"inspect", "--help"},
		{"snapshot", "--help"},
		{"snapshot", "import", "--help"},
	} {
		var out, errBuf bytes.Buffer
		code := runWithConfig(args, cliConfig{apiBaseURL: "https://api.github.com"}, &out, &errBuf)
		if code != 0 || out.Len() == 0 || errBuf.Len() != 0 {
			t.Errorf("help %v: code=%d stdout=%q stderr=%q", args, code, out.String(), errBuf.String())
		}
	}

	// Unknown help topic returns exit 2.
	var out, errBuf bytes.Buffer
	if code := runWithConfig([]string{"help", "bogus"}, cliConfig{}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 for unknown help topic, got %d", code)
	}

	// Extra arguments on top-level help and version forms are rejected.
	for _, args := range [][]string{
		{"version", "extra"},
		{"version", "--bogus"},
		{"--version", "extra"},
		{"help", "archive", "extra"},
		{"-h", "archive"},
		{"help", "--help", "extra"},
	} {
		out.Reset()
		errBuf.Reset()
		if code := runWithConfig(args, cliConfig{}, &out, &errBuf); code != 2 {
			t.Errorf("%v: expected exit 2, got %d (stdout=%q stderr=%q)", args, code, out.String(), errBuf.String())
		}
	}

	// Unexpected positional arg on archive hints --repo.
	out.Reset()
	errBuf.Reset()
	if code := runWithConfig([]string{"archive", "acme/widget"}, cliConfig{}, &out, &errBuf); code != 2 || !strings.Contains(errBuf.String(), "--repo acme/widget") {
		t.Fatalf("expected exit 2 with --repo hint, got code=%d stderr=%s", code, errBuf.String())
	}

	// Version formatting with build metadata.
	origVer, origCommit, origDate := version, commit, buildDate
	version, commit, buildDate = "v0.1.0", "abcdef1234567890", "2026-12-20"
	out.Reset()
	code := runWithConfig([]string{"version"}, cliConfig{}, &out, &errBuf)
	version, commit, buildDate = origVer, origCommit, origDate
	if code != 0 || strings.TrimSpace(out.String()) != "hypomnema git-forge v0.1.0 (format v1, commit abcdef123456, built 2026-12-20)" {
		t.Fatalf("unexpected version output: code=%d out=%q", code, out.String())
	}

	// Disclosure warning surfaces repo push risks before failing, and inspect accepts trailing flags.
	repoDir := t.TempDir()
	env := isolatedEnv(t, "")
	gitEnv := append(append([]string(nil), env...),
		"GIT_AUTHOR_NAME=Source", "GIT_AUTHOR_EMAIL=source@example.com",
		"GIT_COMMITTER_NAME=Source", "GIT_COMMITTER_EMAIL=source@example.com",
	)
	_, _ = runCmd(t, repoDir, gitEnv, "git", "init", "-b", "main")
	_ = os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("src\n"), 0o644)
	_, _ = runCmd(t, repoDir, gitEnv, "git", "add", "README.md")
	_, _ = runCmd(t, repoDir, gitEnv, "git", "commit", "-m", "init")
	_, _ = runCmd(t, repoDir, gitEnv, "git", "remote", "add", "origin", "https://github.com/acme/widget.git")
	_, _ = runCmd(t, repoDir, gitEnv, "git", "config", "remote.origin.mirror", "true")

	out.Reset()
	errBuf.Reset()
	code = runWithConfig([]string{"archive", "--repo-dir", repoDir}, cliConfig{}, &out, &errBuf)
	if code != 1 || !strings.Contains(errBuf.String(), "push-risk [mirror_remote]") || !strings.Contains(errBuf.String(), "hint:") {
		t.Fatalf("expected push-risk disclosure and hint, got code=%d stderr=%s", code, errBuf.String())
	}

	// Import baseline and verify trailing flag order on `inspect pr 42 --json` and refined status/verify sections.
	baseFixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_baseline"))
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := runWithConfig([]string{"snapshot", "import", "--from", baseFixture, "--repo-dir", repoDir, "--acknowledge-disclosure"}, cliConfig{}, &out, &errBuf); code != 0 {
		t.Fatalf("snapshot import failed: code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "push-risk [mirror_remote]") {
		t.Fatalf("expected pre-write push-risk disclosure even with --acknowledge-disclosure, got stderr=%s", errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "disclosure: created local orphan branch") {
		t.Fatalf("expected post-init disclosure reminder, got stderr=%s", errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := runWithConfig([]string{"snapshot", "import", "--from", baseFixture, "--repo-dir", repoDir, "--json"}, cliConfig{}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), `"tip_oid"`) || strings.Contains(out.String(), `"TipOID"`) {
		t.Fatalf("snapshot import --json fields not snake_case: code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := runWithConfig([]string{"inspect", "pr", "42", "--json", "--repo-dir", repoDir}, cliConfig{}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), `"issue_id": "8728581234567890123"`) {
		t.Fatalf("inspect trailing flags failed: code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := runWithConfig([]string{"status", "--repo-dir", repoDir}, cliConfig{}, &out, &errBuf); code != 0 {
		t.Fatalf("status failed: code=%d err=%s", code, errBuf.String())
	}
	for _, want := range []string{"Archive / Identity:", "Freshness & Coverage", "Uncertainty / Unconfirmed Records:", "Known Exclusions & Limitations:", "Hooks & Publication-Risk Diagnostics:"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status output missing section %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	errBuf.Reset()
	if code := runWithConfig([]string{"verify", "--repo-dir", repoDir}, cliConfig{}, &out, &errBuf); code != 0 {
		t.Fatalf("verify failed: code=%d err=%s", code, errBuf.String())
	}
	for _, want := range []string{"Integrity: PASS", "Freshness & Coverage", "Uncertainty:", "Known Exclusions & Limitations:", "metadata_only_profile"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("verify output missing section %q:\n%s", want, out.String())
		}
	}
}

func TestVerifyRemotesDivergedReportedWithoutIntegrityFailure(t *testing.T) {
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
	_, _ = runCmd(t, repoDir, gitEnv, "git", "add", "README.md")
	_, _ = runCmd(t, repoDir, gitEnv, "git", "commit", "-m", "init")

	baseFixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_baseline"))
	if err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if code := runWithConfig([]string{"snapshot", "import", "--from", baseFixture, "--repo-dir", repoDir, "--acknowledge-disclosure"}, cliConfig{}, &out, &errBuf); code != 0 {
		t.Fatalf("snapshot import failed: code=%d stderr=%s", code, errBuf.String())
	}
	oidAOut, err := runCmd(t, repoDir, gitEnv, "git", "rev-parse", "refs/heads/forge-history")
	if err != nil {
		t.Fatalf("rev-parse baseline: %v\n%s", err, oidAOut)
	}
	treeOut, err := runCmd(t, repoDir, gitEnv, "git", "rev-parse", "refs/heads/forge-history^{tree}")
	if err != nil {
		t.Fatalf("rev-parse tree: %v\n%s", err, treeOut)
	}
	oidBOut, err := runCmd(t, repoDir, gitEnv, "git", "commit-tree", strings.TrimSpace(treeOut), "-m", "divergent root")
	if err != nil {
		t.Fatalf("commit-tree: %v\n%s", err, oidBOut)
	}
	if out, err := runCmd(t, repoDir, gitEnv, "git", "update-ref", "refs/remotes/origin/forge-history", strings.TrimSpace(oidAOut)); err != nil {
		t.Fatalf("update origin ref: %v\n%s", err, out)
	}
	if out, err := runCmd(t, repoDir, gitEnv, "git", "update-ref", "refs/remotes/upstream/forge-history", strings.TrimSpace(oidBOut)); err != nil {
		t.Fatalf("update upstream ref: %v\n%s", err, out)
	}
	if out, err := runCmd(t, repoDir, gitEnv, "git", "update-ref", "-d", "refs/heads/forge-history"); err != nil {
		t.Fatalf("delete local archive ref: %v\n%s", err, out)
	}

	out.Reset()
	errBuf.Reset()
	if code := runWithConfig([]string{"verify", "--repo-dir", repoDir}, cliConfig{}, &out, &errBuf); code != 0 {
		t.Fatalf("verify diverged remotes exited %d: stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	for _, want := range []string{"Integrity: NOT CHECKED", "Sync state: remotes_diverged"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("verify text output missing %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	errBuf.Reset()
	if code := runWithConfig([]string{"verify", "--json", "--repo-dir", repoDir}, cliConfig{}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), `"sync_state": "remotes_diverged"`) {
		t.Fatalf("verify JSON diverged output failed: code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
}

func TestEmitCLIErrorCancellationOutcomes(t *testing.T) {
	cases := []struct {
		cmd  string
		err  error
		want string
	}{
		{"archive", &gitstore.PublishError{Err: context.Canceled, Committed: true, TipOID: "abc"}, "archive canceled; archive ref was updated to abc"},
		{"snapshot import", &gitstore.PublishError{Err: context.Canceled, VerifiedUnchanged: true}, "snapshot import canceled; the selected archive ref and checkpoints were not modified"},
		{"sync", &gitstore.PublishError{Err: context.Canceled}, "sync canceled; archive ref state is unverified"},
	}
	for _, tc := range cases {
		var buf bytes.Buffer
		if code := emitCLIError(&buf, tc.cmd, tc.err, "", ""); code != 130 || !strings.Contains(buf.String(), tc.want) {
			t.Errorf("%s: code=%d stderr=%q, want %q", tc.cmd, code, buf.String(), tc.want)
		}
	}
}

func TestCLISharedRepositoryRiskIsScopedAndPrecedesNetwork(t *testing.T) {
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
	_, _ = runCmd(t, repoDir, gitEnv, "git", "add", "README.md")
	_, _ = runCmd(t, repoDir, gitEnv, "git", "commit", "-m", "init")
	_, _ = runCmd(t, repoDir, gitEnv, "git", "remote", "add", "origin", "https://github.com/acme/widget.git")

	storeMarker := filepath.Join(repoDir, ".jj", "repo", "store")
	if err := os.MkdirAll(storeMarker, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storeMarker, "git_target"), []byte("../../../.git"), 0o644); err != nil {
		t.Fatal(err)
	}

	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	cfg := cliConfig{apiBaseURL: srv.URL, httpClient: srv.Client()}
	baseFixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_baseline"))
	if err != nil {
		t.Fatal(err)
	}
	incFixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_incremental"))
	if err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := runWithConfig(args, cfg, &out, &errBuf)
		return code, out.String(), errBuf.String()
	}

	code, _, errText := run("snapshot", "import", "--from", baseFixture, "--repo-dir", repoDir, "--acknowledge-disclosure")
	if code != 1 || !strings.Contains(errText, "exposure=shared") || !strings.Contains(errText, "--acknowledge-shared-repo-risk") {
		t.Fatalf("expected shared-repo refusal before write, code=%d stderr=%s", code, errText)
	}
	if out, err := runCmd(t, repoDir, gitEnv, "rev-parse", "--verify", "refs/heads/forge-history"); err == nil {
		t.Fatalf("refusal created archive ref: %s", out)
	}

	code, _, errText = run("snapshot", "import", "--from", baseFixture, "--repo-dir", repoDir, "--acknowledge-disclosure", "--acknowledge-shared-repo-risk", "refs/heads/forge-history-other")
	if code != 1 || !strings.Contains(errText, "refs/heads/forge-history-other") {
		t.Fatalf("expected wrong-ref acknowledgment refusal, code=%d stderr=%s", code, errText)
	}

	code, _, errText = run("snapshot", "import", "--from", baseFixture, "--repo-dir", repoDir, "--acknowledge-disclosure", "--acknowledge-shared-repo-risk", "refs/heads/forge-history")
	if code != 0 {
		t.Fatalf("scoped acknowledgment import failed: code=%d stderr=%s", code, errText)
	}
	code, _, errText = run("snapshot", "import", "--from", incFixture, "--repo-dir", repoDir)
	if code != 1 || !strings.Contains(errText, "exposure=shared") {
		t.Fatalf("acknowledgment must not persist to next operation, code=%d stderr=%s", code, errText)
	}

	code, outText, errText := run("status", "--repo-dir", repoDir)
	if code != 0 || !strings.Contains(outText, "Shared Jujutsu Repository Risk:") || !strings.Contains(outText, "exposure=shared") || !strings.Contains(outText, ".jj") {
		t.Fatalf("status did not report shared risk: code=%d out=%s err=%s", code, outText, errText)
	}
	code, outText, errText = run("status", "--repo-dir", repoDir, "--json")
	if code != 0 || !strings.Contains(outText, `"shared_repository"`) || !strings.Contains(outText, `"exposure": "shared"`) {
		t.Fatalf("status JSON missing shared report: code=%d out=%s err=%s", code, outText, errText)
	}

	// sync must refuse before any network request or object write.
	beforeTip, err := runCmd(t, repoDir, gitEnv, "git", "rev-parse", "refs/heads/forge-history")
	if err != nil {
		t.Fatalf("rev-parse baseline: %v\n%s", err, beforeTip)
	}
	code, _, errText = run("sync", "--repo-dir", repoDir)
	if code != 1 || !strings.Contains(errText, "exposure=shared") {
		t.Fatalf("sync shared refusal failed: code=%d stderr=%s", code, errText)
	}
	afterTip, err := runCmd(t, repoDir, gitEnv, "git", "rev-parse", "refs/heads/forge-history")
	if err != nil {
		t.Fatalf("rev-parse after refusal: %v\n%s", err, afterTip)
	}
	if beforeTip != afterTip {
		t.Fatalf("sync refusal moved archive tip: before=%s after=%s", beforeTip, afterTip)
	}

	// archive must refuse before source resolution or network collection.
	fresh := t.TempDir()
	if out, err := runCmd(t, fresh, gitEnv, "git", "init", "-b", "main"); err != nil {
		t.Fatalf("fresh init: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(fresh, "README.md"), []byte("src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = runCmd(t, fresh, gitEnv, "git", "add", "README.md")
	_, _ = runCmd(t, fresh, gitEnv, "git", "commit", "-m", "init")
	_, _ = runCmd(t, fresh, gitEnv, "git", "remote", "add", "origin", "https://github.com/acme/widget.git")
	freshMarker := filepath.Join(fresh, ".jj", "repo", "store")
	if err := os.MkdirAll(freshMarker, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(freshMarker, "git_target"), []byte("../../../.git"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errText = run("archive", "--repo-dir", fresh, "--acknowledge-disclosure")
	if code != 1 || !strings.Contains(errText, "exposure=shared") {
		t.Fatalf("archive shared refusal failed: code=%d stderr=%s", code, errText)
	}
	if requests != 0 {
		t.Fatalf("refusal contacted the network %d times", requests)
	}
}

func TestSnapshotImportNamedArchiveAndPinnedParent(t *testing.T) {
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
	baseFixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_baseline"))
	if err != nil {
		t.Fatal(err)
	}
	incFixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_incremental"))
	if err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if code := runWithConfig([]string{"snapshot", "import", "--from", baseFixture, "--repo-dir", repoDir, "--archive-name", "replacement", "--acknowledge-disclosure", "--json"}, cliConfig{}, &out, &errBuf); code != 0 {
		t.Fatalf("named snapshot import failed: code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"ref": "refs/heads/forge-history-replacement"`) {
		t.Fatalf("named snapshot import ref mismatch: %s", out.String())
	}
	const namedRef = "refs/heads/forge-history-replacement"
	before, err := runCmd(t, repoDir, gitEnv, "git", "rev-parse", namedRef)
	if err != nil {
		t.Fatalf("named ref missing after import: %v\n%s", err, before)
	}
	if out, err := runCmd(t, repoDir, gitEnv, "git", "rev-parse", "--verify", "refs/heads/forge-history"); err == nil {
		t.Fatalf("named import created default ref: %s", out)
	}
	before = strings.TrimSpace(before)
	out.Reset()
	errBuf.Reset()
	if code := runWithConfig([]string{"snapshot", "import", "--from", incFixture, "--repo-dir", repoDir, "--archive-name", "replacement"}, cliConfig{}, &out, &errBuf); code != 0 {
		t.Fatalf("named incremental import failed: code=%d stderr=%s", code, errBuf.String())
	}
	after, err := runCmd(t, repoDir, gitEnv, "git", "rev-parse", namedRef)
	if err != nil {
		t.Fatal(err)
	}
	after = strings.TrimSpace(after)
	if after == before {
		t.Fatal("named incremental import did not advance named ref")
	}
	if out, err := runCmd(t, repoDir, gitEnv, "git", "merge-base", "--is-ancestor", before, after); err != nil {
		t.Fatalf("named incremental import is not a descendant of pinned parent: %v\n%s", err, out)
	}
}

func TestActionableHintsForCommonSentinels(t *testing.T) {
	for _, err := range []error{
		gitstore.ErrSymbolicRef,
		gitstore.ErrInvalidArchive,
		gitstore.ErrMissingObjects,
		github.ErrNotFound,
	} {
		if hint := actionableHint(err, ""); hint == "" {
			t.Errorf("missing actionable hint for %v", err)
		}
	}
}
