package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/curedbylethe/hypomnema/internal/archive"
	"github.com/curedbylethe/hypomnema/internal/github"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

func initE2ERepo(t *testing.T) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	env := isolatedEnv(t, "")
	gitEnv := append(append([]string(nil), env...),
		"GIT_AUTHOR_NAME=Source", "GIT_AUTHOR_EMAIL=source@example.com",
		"GIT_COMMITTER_NAME=Source", "GIT_COMMITTER_EMAIL=source@example.com",
	)
	if out, err := runCmd(t, dir, gitEnv, "git", "init", "-b", "main"); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("source-v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runCmd(t, dir, gitEnv, "git", "add", "app.txt"); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if out, err := runCmd(t, dir, gitEnv, "git", "commit", "-m", "init source"); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	if out, err := runCmd(t, dir, gitEnv, "git", "remote", "add", "origin", "https://github.com/acme/widget.git"); err != nil {
		t.Fatalf("git remote add: %v\n%s", err, out)
	}
	return dir, gitEnv
}

type e2eMockServer struct {
	mu           sync.Mutex
	srv          *httptest.Server
	serverTime   time.Time
	slug         string
	repoID       github.FlexibleID
	pullBody     string
	ownerID      string
	visibility   string
	issueBody    string
	requests     atomic.Int32
	failMode     string
	blockSync    chan struct{}
	syncEntered  chan struct{}
	beforeSyncFn func()
}

func newE2EMockServer(t *testing.T) *e2eMockServer {
	t.Helper()
	m := &e2eMockServer{
		serverTime: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC),
		slug:       "acme/widget",
		repoID:     "1503558971",
		ownerID:    "106576103",
		visibility: "public",
		issueBody:  "initial issue body",
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.requests.Add(1)
		m.mu.Lock()
		fm := m.failMode
		st := m.serverTime
		slug := m.slug
		repoID, pullBody := m.repoID, m.pullBody
		ownerID := m.ownerID
		vis := m.visibility
		issBody := m.issueBody
		blockCh := m.blockSync
		enteredCh := m.syncEntered
		beforeFn := m.beforeSyncFn
		m.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-GitHub-Api-Version-Selected", github.PinnedAPIVersion)
		w.Header().Set("Date", st.Format(http.TimeFormat))

		if fm == "sso" {
			w.Header().Set("X-GitHub-SSO", `required; url=https://github.com/orgs/acme/sso`)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if fm == "500" && strings.HasSuffix(r.URL.Path, "/issues") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"server error"}`))
			return
		}
		if fm == "403" && strings.HasSuffix(r.URL.Path, "/issues") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
			return
		}
		if fm == "429" && strings.HasSuffix(r.URL.Path, "/issues") {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"rate limit"}`))
			return
		}
		if fm == "truncated_json" && strings.HasSuffix(r.URL.Path, "/issues") {
			_, _ = w.Write([]byte(`[{"id":9001`))
			return
		}
		if beforeFn != nil && strings.HasSuffix(r.URL.Path, "/issues") {
			beforeFn()
		}
		if blockCh != nil && strings.HasSuffix(r.URL.Path, "/issues") {
			if enteredCh != nil {
				select {
				case enteredCh <- struct{}{}:
				default:
				}
			}
			select {
			case <-blockCh:
			case <-r.Context().Done():
				return
			}
		}

		p := r.URL.Path
		repoURL := m.srv.URL + "/repos/" + slug
		const itemTime = "2026-12-17T10:00:00Z"
		switch {
		case p == "/repos/"+slug || (pullBody != "" && p == "/repos/acme/widget"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": repoID, "full_name": slug,
				"owner":             map[string]any{"id": ownerID, "login": "acme", "type": "Organization"},
				"private":           vis == "private",
				"visibility":        vis,
				"has_issues":        true,
				"has_pull_requests": true,
			})
		case pullBody != "" && strings.HasSuffix(p, "/pulls"):
			_ = json.NewEncoder(w).Encode([]github.PullRequestDTO{{
				ID: "8101", Number: 42, URL: repoURL + "/pulls/42",
				HTMLURL: "https://github.com/" + slug + "/pull/42",
				Title:   "PR 42", Body: &pullBody, State: "open", CreatedAt: itemTime, UpdatedAt: itemTime,
				Base: github.GitRefDTO{Ref: "main", SHA: strings.Repeat("b", 40), Label: "acme:main",
					Repo: &github.RepoRefDTO{ID: repoID, FullName: slug}},
				Head: github.GitRefDTO{Ref: "feature", SHA: strings.Repeat("c", 40), Label: "acme:feature"},
			}})
		case pullBody != "" && strings.HasSuffix(p, "/issues") && r.URL.Query().Get("since") == "":
			_ = json.NewEncoder(w).Encode([]github.IssueDTO{{
				ID: "8102", Number: 42, URL: repoURL + "/issues/42",
				HTMLURL: "https://github.com/" + slug + "/pull/42",
				Title:   "PR 42", State: "open", CreatedAt: itemTime, UpdatedAt: itemTime,
				PullRequest: &github.PullRequestMarkerDTO{URL: repoURL + "/pulls/42"},
			}})
		case strings.HasSuffix(p, "/labels"), strings.HasSuffix(p, "/milestones"), strings.HasSuffix(p, "/pulls/comments"), strings.HasSuffix(p, "/pulls"), strings.HasSuffix(p, "/pulls/42/reviews"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(p, "/issues/comments"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(p, "/issues"):
			if r.URL.Query().Get("since") != "" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 9001, "number": 17, "url": m.srv.URL + "/repos/" + slug + "/issues/17",
				"html_url": "https://github.com/" + slug + "/issues/17",
				"title":    "Issue 17", "body": issBody, "state": "open",
				"user":      map[string]any{"id": 1, "login": "alice", "type": "User"},
				"assignees": []any{}, "labels": []any{}, "locked": false,
				"created_at": "2026-12-18T10:00:00Z", "updated_at": "2026-12-18T10:00:00Z", "comments": 0,
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func captureE2ESourceState(t *testing.T, dir string, gitEnv []string) map[string]string {
	t.Helper()
	head, _ := runCmd(t, dir, gitEnv, "git", "rev-parse", "HEAD")
	mainRef, _ := runCmd(t, dir, gitEnv, "git", "rev-parse", "refs/heads/main")
	idx, _ := os.ReadFile(filepath.Join(dir, ".git", "index"))
	cfg, _ := os.ReadFile(filepath.Join(dir, ".git", "config"))
	app, _ := os.ReadFile(filepath.Join(dir, "app.txt"))
	return map[string]string{
		"HEAD":    head,
		"main":    mainRef,
		"index":   string(idx),
		"config":  string(cfg),
		"app.txt": string(app),
	}
}

func assertE2ESourceState(t *testing.T, before, after map[string]string) {
	t.Helper()
	for k, bv := range before {
		if after[k] != bv {
			t.Fatalf("source %s mutated", k)
		}
	}
}

func TestE2EFailureRecoveryCancellationAndStorageHazards(t *testing.T) {
	t.Setenv("HYPOMNEMA_GITHUB_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")

	m := newE2EMockServer(t)
	dir, gitEnv := initE2ERepo(t)
	cfg := cliConfig{apiBaseURL: m.srv.URL}
	invoke := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := runWithConfig(args, cfg, &out, &errBuf)
		return code, out.String(), errBuf.String()
	}

	// Authenticated baseline so we can also test authenticated -> anonymous downgrade.
	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("mock-ro-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _ = runCmd(t, dir, gitEnv, "git", "config", "remote.origin.mirror", "true")
	if code, _, errOut := invoke("archive", "--repo-dir", dir, "--acknowledge-disclosure", "--token-file", tokFile); code != 0 {
		t.Fatalf("baseline archive failed: code=%d stderr=%s", code, errOut)
	} else if !strings.Contains(errOut, "push-risk [mirror_remote]") {
		t.Fatalf("expected pre-write push-risk disclosure with --acknowledge-disclosure, got stderr=%s", errOut)
	}
	srcBefore := captureE2ESourceState(t, dir, gitEnv)
	tipBefore, _ := runCmd(t, dir, gitEnv, "git", "rev-parse", archive.ArchiveRef)
	manifestBefore, _ := runCmd(t, dir, gitEnv, "git", "show", archive.ArchiveRef+":manifest.json")

	// 1. authenticated -> anonymous downgrade fails closed.
	if code, _, errOut := invoke("sync", "--repo-dir", dir); code != 1 || !strings.Contains(errOut, "hint:") {
		t.Fatalf("expected downgrade fail-closed with hint, code=%d stderr=%s", code, errOut)
	}

	// 2. SSO, 500, 403, truncated JSON preserve tip, manifest, and source bytes.
	for _, fm := range []string{"sso", "500", "403", "truncated_json"} {
		m.mu.Lock()
		m.failMode = fm
		m.serverTime = m.serverTime.Add(time.Minute)
		m.mu.Unlock()
		if code, _, errOut := invoke("sync", "--repo-dir", dir, "--token-file", tokFile); code != 1 {
			t.Fatalf("expected failure for mode=%s, code=%d stderr=%s", fm, code, errOut)
		}
		tipNow, _ := runCmd(t, dir, gitEnv, "git", "rev-parse", archive.ArchiveRef)
		manifestNow, _ := runCmd(t, dir, gitEnv, "git", "show", archive.ArchiveRef+":manifest.json")
		if tipNow != tipBefore || manifestNow != manifestBefore {
			t.Fatalf("mode=%s altered archive tip or manifest", fm)
		}
		assertE2ESourceState(t, srcBefore, captureE2ESourceState(t, dir, gitEnv))
	}

	// 3. Cancellation mid-crawl via canceled client context leaves no lock and preserves tip.
	m.mu.Lock()
	m.failMode = ""
	m.blockSync = make(chan struct{})
	m.syncEntered = make(chan struct{}, 1)
	m.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-m.syncEntered
		cancel()
	}()
	c, err := github.NewClient(github.ClientOptions{BaseURL: m.srv.URL, Token: "mock-ro-token"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := gitstore.Open(context.Background(), dir, gitstore.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, _, prevSnap, err := st.LoadSnapshot(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	var cancelErrBuf bytes.Buffer
	_, sErr := github.Sync(ctx, c, prevSnap, github.RunOptions{RepoSlug: "acme/widget"})
	close(m.blockSync)
	if code := emitCLIError(&cancelErrBuf, "sync", sErr, "mock-ro-token", "authenticated"); code != 130 || !strings.Contains(cancelErrBuf.String(), "were not modified") {
		t.Fatalf("expected exit 130 cancellation notice, code=%d stderr=%s", code, cancelErrBuf.String())
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".git", "refs", "heads", "forge-history.lock")); !os.IsNotExist(statErr) {
		t.Fatalf("unexpected lock file after cancellation")
	}

	// 4. Mid-crawl concurrent tip movement fails closed via ExpectedParentOID.
	m.mu.Lock()
	m.blockSync = nil
	m.syncEntered = nil
	bumped := false
	m.beforeSyncFn = func() {
		m.mu.Lock()
		if bumped {
			m.mu.Unlock()
			return
		}
		bumped = true
		m.mu.Unlock()
		// Advance forge-history out of band using a separate client snapshot.
		inc, err := archive.LoadFixtureDir(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_baseline"))
		if err != nil {
			return
		}
		inc.Manifest.Origin = prevSnap.Manifest.Origin
		inc.Manifest.Run.Start = "2026-12-19T12:00:00Z"
		inc.Manifest.Run.End = "2026-12-19T12:00:01Z"
		inc.Manifest.Access = prevSnap.Manifest.Access
		for _, fam := range archive.RequiredCoverageFamilies {
			cv := inc.Manifest.Coverage[fam]
			if cv.Mode != "excluded" {
				cp := "2026-12-19T12:00:00Z"
				cv.Checkpoint = &cp
				cv.LastFull = &cp
				inc.Manifest.Coverage[fam] = cv
			}
		}
		_, _ = st.Publish(context.Background(), inc, gitstore.PublishOptions{})
	}
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	m.mu.Unlock()
	if code, _, errOut := invoke("sync", "--repo-dir", dir, "--token-file", tokFile); code != 1 || !strings.Contains(errOut, "concurrently") {
		t.Fatalf("expected concurrent modification error, code=%d stderr=%s", code, errOut)
	}
	m.mu.Lock()
	m.beforeSyncFn = nil
	m.mu.Unlock()

	// 5. Stale lock file fails closed with hint and never auto-deletes lock.
	lockPath := filepath.Join(dir, ".git", "refs", "heads", "forge-history.lock")
	if err := os.WriteFile(lockPath, []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	// Advance past the 12:00:00Z checkpoint written during step 4's concurrent-writer test.
	m.serverTime = time.Date(2026, 12, 19, 12, 5, 0, 0, time.UTC)
	m.mu.Unlock()
	if code, _, errOut := invoke("sync", "--repo-dir", dir, "--token-file", tokFile); code != 1 || !strings.Contains(errOut, "never deletes locks") {
		t.Fatalf("expected lock contention hint, code=%d stderr=%s", code, errOut)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("Hypomnema unexpectedly deleted lock file: %v", err)
	}
	_ = os.Remove(lockPath)

	// 6. Rejecting reference-transaction hook fails closed with hint.
	hookPath := filepath.Join(dir, ".git", "hooks", "reference-transaction")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	m.mu.Unlock()
	if code, _, errOut := invoke("sync", "--repo-dir", dir, "--token-file", tokFile); code != 1 || !strings.Contains(errOut, "hook") {
		t.Fatalf("expected hook rejection hint, code=%d stderr=%s", code, errOut)
	}
	_ = os.Remove(hookPath)

	// 7. Linked worktree checking out forge-history fails closed with hint.
	wtDir := filepath.Join(t.TempDir(), "wt-arch")
	if out, err := runCmd(t, dir, gitEnv, "git", "worktree", "add", wtDir, "forge-history"); err != nil {
		t.Fatalf("worktree add: %v\n%s", err, out)
	}
	if code, _, errOut := invoke("sync", "--repo-dir", dir, "--token-file", tokFile); code != 1 || !strings.Contains(errOut, "checked out") {
		t.Fatalf("expected checked-out branch error, code=%d stderr=%s", code, errOut)
	}
	_, _ = runCmd(t, dir, gitEnv, "git", "worktree", "remove", wtDir)

	// 8. Verify archive remains healthy.
	if code, out, errOut := invoke("verify", "--repo-dir", dir); code != 0 || !strings.Contains(out, "Integrity: PASS") {
		t.Fatalf("final verify failed: code=%d stdout=%s stderr=%s", code, out, errOut)
	}

	// 9. Symbolic forge-history ref fails closed via CLI.
	symDir, symEnv := initE2ERepo(t)
	_, _ = runCmd(t, symDir, symEnv, "git", "symbolic-ref", archive.ArchiveRef, "refs/heads/main")
	if code, _, errOut := invoke("status", "--repo-dir", symDir); code != 1 || !strings.Contains(errOut, "symbolic") {
		t.Fatalf("expected symbolic ref error, code=%d stderr=%s", code, errOut)
	}

	// 10. Hostile GIT_DIR env var fails closed via real compiled binary with actionable hint.
	binPath := filepath.Join(t.TempDir(), "git-forge")
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	hostileEnv := append(append([]string(nil), gitEnv...), "GIT_DIR=/nonexistent")
	if out, err := runCmd(t, dir, hostileEnv, binPath, "status", "--repo-dir", dir); err == nil || !strings.Contains(out, "hint:") || !strings.Contains(out, "GIT_DIR") {
		t.Fatalf("expected hostile GIT_DIR rejection with hint, err=%v out=%s", err, out)
	}
}

func TestE2EPortabilityCloneContinuationAndIncidentRehearsal(t *testing.T) {
	t.Setenv("HYPOMNEMA_GITHUB_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")

	m := newE2EMockServer(t)
	dir, gitEnv := initE2ERepo(t)
	cfg := cliConfig{apiBaseURL: m.srv.URL}
	invoke := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := runWithConfig(args, cfg, &out, &errBuf)
		return code, out.String(), errBuf.String()
	}

	// Create disposable bare remote.
	bareDir := filepath.Join(t.TempDir(), "origin.git")
	if out, err := runCmd(t, t.TempDir(), gitEnv, "git", "init", "--bare", "-b", "main", bareDir); err != nil {
		t.Fatalf("bare init: %v\n%s", err, out)
	}
	_, _ = runCmd(t, dir, gitEnv, "git", "remote", "set-url", "origin", bareDir)

	// Archive with explicit --repo (since origin points at local bare dir).
	if code, _, errOut := invoke("archive", "--repo-dir", dir, "--repo", "acme/widget", "--allow-source-mismatch", "--acknowledge-disclosure"); code != 0 {
		t.Fatalf("archive failed: code=%d stderr=%s", code, errOut)
	}
	rootTip, _ := runCmd(t, dir, gitEnv, "git", "rev-parse", archive.ArchiveRef)
	rootTip = strings.TrimSpace(rootTip)

	// Narrow push transfers zero archive refs/objects.
	if out, err := runCmd(t, dir, gitEnv, "git", "push", "origin", "refs/heads/main:refs/heads/main"); err != nil {
		t.Fatalf("narrow push: %v\n%s", err, out)
	}
	if refs, _ := runCmd(t, bareDir, gitEnv, "git", "for-each-ref"); strings.Contains(refs, "forge-history") {
		t.Fatalf("narrow push leaked forge-history: %s", refs)
	}
	if _, err := exec.Command("git", "--git-dir="+bareDir, "cat-file", "-e", rootTip).CombinedOutput(); err == nil {
		t.Fatalf("narrow push leaked archive commit %s", rootTip)
	}

	// Intentional push travels to fresh clone; disconnect remote and inspect offline.
	if out, err := runCmd(t, dir, gitEnv, "git", "push", "origin", "refs/heads/forge-history:refs/heads/forge-history"); err != nil {
		t.Fatalf("explicit archive push: %v\n%s", err, out)
	}
	shallowDir := filepath.Join(t.TempDir(), "shallow")
	if out, err := runCmd(t, t.TempDir(), gitEnv, "git", "clone", "--depth=1", "--branch", "forge-history", "file://"+bareDir, shallowDir); err != nil {
		t.Fatalf("shallow clone: %v\n%s", err, out)
	}
	if code, out, _ := invoke("verify", "--repo-dir", shallowDir); code != 1 || !strings.Contains(out, "Shallow:   true") || !strings.Contains(out, "Integrity: FAIL") {
		t.Fatalf("expected shallow clone verify FAIL, code=%d out=%s", code, out)
	}
	cloneDir := filepath.Join(t.TempDir(), "clone")
	if out, err := runCmd(t, t.TempDir(), gitEnv, "git", "clone", bareDir, cloneDir); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	if err := os.RemoveAll(bareDir); err != nil {
		t.Fatal(err)
	}

	if code, out, errOut := invoke("status", "--repo-dir", cloneDir); code != 0 || !strings.Contains(out, "remote_only") {
		t.Fatalf("clone status failed: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	const trackingRef = "refs/remotes/origin/forge-history"
	code, out, errOut := invoke("status", "--repo-dir", cloneDir, "--json")
	var status gitstore.StatusReport
	if err := json.Unmarshal([]byte(out), &status); code != 0 || err != nil ||
		status.TargetRef != trackingRef || status.HasLocal || status.SyncState != "remote_only" ||
		len(status.RemoteArchives) != 1 || status.RemoteArchives[0].OID != rootTip {
		t.Fatalf("single archive JSON: code=%d decode=%v stdout=%s stderr=%s", code, err, out, errOut)
	}
	code, out, errOut = invoke("status", "--repo-dir", cloneDir, "--all", "--json")
	var inventory gitstore.ArchiveInventory
	if err := json.Unmarshal([]byte(out), &inventory); code != 0 || err != nil ||
		inventory.RemoteFreshness != "unknown" || len(inventory.Archives) != 1 ||
		inventory.Archives[0].Ref != trackingRef || inventory.Archives[0].OID != rootTip {
		t.Fatalf("clone inventory: code=%d decode=%v stdout=%s stderr=%s", code, err, out, errOut)
	}
	if code, out, errOut := invoke("status", "--repo-dir", cloneDir, "--all"); code != 0 ||
		!strings.Contains(out, trackingRef+" "+rootTip) || !strings.Contains(out, "Live remote freshness is unknown.") {
		t.Fatalf("clone inventory text: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if code, _, _ := invoke("status", "--repo-dir", cloneDir, "--all", "--ref", trackingRef); code != 2 {
		t.Fatalf("expected conflicting status flags to exit 2, got %d", code)
	}
	if code, out, errOut := invoke("verify", "--repo-dir", cloneDir); code != 0 || !strings.Contains(out, "Integrity: PASS") {
		t.Fatalf("clone verify failed: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if grepOut, err := runCmd(t, cloneDir, gitEnv, "git", "grep", "-n", "-i", "-F", "initial issue body", "refs/remotes/origin/forge-history", "--", "*.json"); err != nil || !strings.Contains(grepOut, "issues/17/record.json") {
		t.Fatalf("plain git grep failed: err=%v out=%s", err, grepOut)
	}

	// Sync in clone continues remote-tracking archive without creating a second root.
	m.mu.Lock()
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	m.mu.Unlock()
	if code, out, errOut := invoke("sync", "--repo-dir", cloneDir, "--repo", "acme/widget", "--allow-source-mismatch"); code != 0 || !strings.Contains(out, "Continued from remote-tracking ref refs/remotes/origin/forge-history") {
		t.Fatalf("clone sync failed: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if code, out, _ := invoke("verify", "--repo-dir", cloneDir); code != 0 || !strings.Contains(out, "Root:      "+rootTip+" (2 commits)") {
		t.Fatalf("expected single root %s with 2 commits, got:\n%s", rootTip, out)
	}

	// Local-behind check fails before making any HTTP calls.
	stClone, err := gitstore.Open(context.Background(), cloneDir, gitstore.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cloneTip, _ := runCmd(t, cloneDir, gitEnv, "git", "rev-parse", archive.ArchiveRef)
	_, _ = runCmd(t, cloneDir, gitEnv, "git", "update-ref", archive.ArchiveRef, rootTip)
	_, _ = runCmd(t, cloneDir, gitEnv, "git", "update-ref", "refs/remotes/origin/forge-history", strings.TrimSpace(cloneTip))
	reqBefore := m.requests.Load()
	if code, _, errOut := invoke("sync", "--repo-dir", cloneDir, "--repo", "acme/widget", "--allow-source-mismatch"); code != 1 || !strings.Contains(errOut, "behind") {
		t.Fatalf("expected local_behind error, code=%d stderr=%s", code, errOut)
	}
	if m.requests.Load() != reqBefore {
		t.Fatalf("local_behind sync spent API requests before failing fast")
	}

	// Sensitive-data incident rehearsal on disposable copy: secret in revision 1 stays reachable after tip update,
	// then unpublished archive-only rebuild removes it while leaving source main/HEAD byte-identical.
	incDir, incEnv := initE2ERepo(t)
	srcBefore := captureE2ESourceState(t, incDir, incEnv)
	const mockSecret = "MOCK_SENSITIVE_VALUE_DO_NOT_RETAIN"
	m.mu.Lock()
	m.issueBody = "leaked " + mockSecret
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	m.mu.Unlock()
	if code, _, errOut := invoke("archive", "--repo-dir", incDir, "--acknowledge-disclosure"); code != 0 {
		t.Fatalf("incident archive 1 failed: code=%d stderr=%s", code, errOut)
	}
	m.mu.Lock()
	m.issueBody = "sanitized body"
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	m.mu.Unlock()
	if code, _, errOut := invoke("sync", "--full", "--repo-dir", incDir); code != 0 {
		t.Fatalf("incident sync failed: code=%d stderr=%s", code, errOut)
	}
	// Secret still reachable in history via git log -S.
	if logOut, err := runCmd(t, incDir, incEnv, "git", "log", "-S", mockSecret, "--oneline", archive.ArchiveRef); err != nil || strings.TrimSpace(logOut) == "" {
		t.Fatalf("expected mock secret reachable in prior revision, err=%v out=%s", err, logOut)
	}
	// Rehearse unpublished archive-only remediation: delete archive ref and rebuild sanitized orphan history.
	if out, err := runCmd(t, incDir, incEnv, "git", "update-ref", "-d", archive.ArchiveRef); err != nil {
		t.Fatalf("delete archive ref: %v\n%s", err, out)
	}
	if code, _, errOut := invoke("archive", "--repo-dir", incDir, "--acknowledge-disclosure"); code != 0 {
		t.Fatalf("rebuilt clean archive failed: code=%d stderr=%s", code, errOut)
	}
	if logOut, _ := runCmd(t, incDir, incEnv, "git", "log", "-S", mockSecret, "--oneline", archive.ArchiveRef); strings.TrimSpace(logOut) != "" {
		t.Fatalf("rebuilt archive still reaches mock secret: %s", logOut)
	}
	if code, out, _ := invoke("verify", "--repo-dir", incDir); code != 0 || !strings.Contains(out, "Integrity: PASS") {
		t.Fatalf("rebuilt archive failed verify:\n%s", out)
	}
	assertE2ESourceState(t, srcBefore, captureE2ESourceState(t, incDir, incEnv))
	_ = stClone
}

func TestE2EIndependentNamedArchives(t *testing.T) {
	t.Setenv("HYPOMNEMA_GITHUB_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	m := newE2EMockServer(t)
	dir, env := initE2ERepo(t)
	git := func(args ...string) string {
		t.Helper()
		out, err := runCmd(t, dir, env, "git", args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(out)
	}
	invoke := func(want int, cmd string, args ...string) (string, string) {
		t.Helper()
		var out, stderr bytes.Buffer
		code := runWithConfig(append([]string{cmd, "--repo-dir", dir}, args...), cliConfig{apiBaseURL: m.srv.URL}, &out, &stderr)
		if code != want {
			t.Fatalf("%s %v returned %d, want %d\n%s\n%s", cmd, args, code, want, &out, &stderr)
		}
		return out.String(), stderr.String()
	}
	ctx := context.Background()
	st, err := gitstore.Open(ctx, dir, gitstore.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	original, err := archive.LoadFixtureDir(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_incremental"))
	if err != nil {
		t.Fatal(err)
	}
	original.Manifest.Origin.Aliases = []string{"acme/previous"}
	pub, err := st.Publish(ctx, original, gitstore.PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}
	oldState := captureE2ESourceState(t, dir, env)
	oldPR := git("show", archive.ArchiveRef+":pulls/42/record.json")
	const named = "refs/heads/forge-history-replacement"
	const firstClock = "2026-12-18T09:00:00Z"

	m.mu.Lock()
	m.serverTime, _ = time.Parse(time.RFC3339, firstClock)
	m.pullBody = "Replacement discussion"
	m.mu.Unlock()

	if _, errOut := invoke(1, "sync", "--allow-owner-change", "--allow-source-mismatch"); !strings.Contains(errOut, "repository_id") {
		t.Fatalf("default sync did not reject reused slug: %s", errOut)
	}
	invoke(1, "sync", "--archive-name", "replacement")
	requests := m.requests.Load()
	for _, name := range []string{"", "../main", "refs/heads/main", "UPPER", "new.lock", "x\ny", "a--b", strings.Repeat("a", 64)} {
		want := 1
		if name == "" {
			want = 2
		}
		invoke(want, "archive", "--archive-name", name, "--acknowledge-disclosure")
	}
	if _, errOut := invoke(1, "archive", "--archive-name", "replacement"); !strings.Contains(errOut, named) {
		t.Fatalf("disclosure did not name target: %s", errOut)
	}
	if m.requests.Load() != requests {
		t.Fatal("invalid or unacknowledged archive selected a GitHub source")
	}
	git("config", "remote.origin.push", named+":"+named)
	oldState = captureE2ESourceState(t, dir, env)
	_, errOut := invoke(0, "archive", "--archive-name", "replacement", "--acknowledge-disclosure")
	if !strings.Contains(errOut, "explicit_archive_push_refspec") ||
		!strings.Contains(errOut, "created local orphan branch "+named) {
		t.Fatalf("selected push risk not reported: %s", errOut)
	}

	namedStore, err := gitstore.Open(ctx, dir, gitstore.OpenOptions{ArchiveName: "replacement"})
	if err != nil {
		t.Fatal(err)
	}
	_, baseOID, baseline, err := namedStore.LoadSnapshot(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if baseOID == pub.TipOID || git("rev-list", "--parents", named) != baseOID ||
		baseline.Manifest.Origin.RepositoryID == original.Manifest.Origin.RepositoryID ||
		baseline.Manifest.Access.Class != "anonymous" || baseline.Manifest.Run.Start != firstClock ||
		len(baseline.Manifest.Origin.Aliases) != 0 || len(baseline.Manifest.Unconfirmed) != 0 {
		t.Fatalf("baseline borrowed prior state: %+v", baseline.Manifest)
	}
	for family, coverage := range baseline.Manifest.Coverage {
		if coverage.Mode != "excluded" && (coverage.Mode != "full" || coverage.From != nil ||
			coverage.Checkpoint == nil || *coverage.Checkpoint != firstClock ||
			coverage.LastFull == nil || *coverage.LastFull != firstClock) {
			t.Fatalf("%s borrowed prior coverage: %+v", family, coverage)
		}
	}
	if got := git("show", named+":pulls/42/record.json"); !strings.Contains(got, "Replacement discussion") || got == oldPR {
		t.Fatalf("incorrect replacement PR 42: %s", got)
	}
	invoke(1, "archive", "--archive-name", "replacement", "--acknowledge-disclosure")

	m.mu.Lock()
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	m.mu.Unlock()
	invoke(0, "sync", "--archive-name", "replacement")
	incrementalOID := git("rev-parse", named)
	if git("rev-parse", named+"^") != baseOID {
		t.Fatal("incremental sync did not update the selected branch")
	}
	for _, cmd := range []string{"status", "verify"} {
		out, _ := invoke(0, cmd, "--ref", named)
		if !strings.Contains(out, "run a full sync with the archive and source selections") ||
			strings.Contains(out, "'git forge sync --full'") {
			t.Fatalf("%s gave unsafe freshness guidance: %s", cmd, out)
		}
	}

	m.mu.Lock()
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	m.slug = "acme/renamed"
	m.ownerID = "888"
	m.mu.Unlock()
	if _, errOut := invoke(1, "sync", "--archive-name", "replacement"); !strings.Contains(errOut, "--allow-owner-change") {
		t.Fatalf("same-ID transfer bypassed confirmation: %s", errOut)
	}
	invoke(0, "sync", "--full", "--archive-name", "replacement", "--allow-owner-change")
	_, syncedOID, synced, err := namedStore.LoadSnapshot(ctx, "")
	if err != nil || git("rev-parse", named+"^") != incrementalOID ||
		synced.Manifest.Origin.Slug != "acme/renamed" || len(synced.Manifest.Origin.Aliases) != 1 ||
		synced.Manifest.Origin.Aliases[0] != "acme/widget" {
		t.Fatalf("same-ID move did not retain selected origin history: %v", err)
	}

	m.mu.Lock()
	m.repoID = "999999"
	m.mu.Unlock()
	if _, errOut := invoke(1, "sync", "--archive-name", "replacement", "--allow-owner-change", "--allow-source-mismatch"); !strings.Contains(errOut, "repository_id") {
		t.Fatalf("named sync did not reject different ID: %s", errOut)
	}
	if git("rev-parse", archive.ArchiveRef) != pub.TipOID || git("show", archive.ArchiveRef+":pulls/42/record.json") != oldPR ||
		git("rev-parse", named) != syncedOID {
		t.Fatal("unexpected archive tip or content change")
	}
	assertE2ESourceState(t, oldState, captureE2ESourceState(t, dir, env))
}

func TestE2EOfflineMigrationRecovery(t *testing.T) {
	t.Setenv("HYPOMNEMA_GITHUB_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")

	dir, env := initE2ERepo(t)
	git := func(t *testing.T, repo string, args ...string) string {
		t.Helper()
		out, err := runCmd(t, repo, env, "git", args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(out)
	}
	forge := func(t *testing.T, repo, api, cmd string, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := runWithConfig(append([]string{cmd, "--repo-dir", repo}, args...), cliConfig{apiBaseURL: api}, &out, &stderr)
		if code != 0 {
			t.Fatalf("%s %v returned %d\n%s\n%s", cmd, args, code, &out, &stderr)
		}
		return strings.TrimSpace(out.String())
	}
	inventory := func(t *testing.T, repo string) map[string]gitstore.ArchiveRefStatus {
		t.Helper()
		raw := forge(t, repo, "", "status", "--all", "--json")
		var report gitstore.ArchiveInventory
		if err := json.Unmarshal([]byte(raw), &report); err != nil || report.RemoteFreshness != "unknown" {
			t.Fatalf("invalid offline inventory: %v\n%s", err, raw)
		}
		refs := make(map[string]gitstore.ArchiveRefStatus)
		for _, row := range report.Archives {
			if row.Origin == nil || row.OID == "" {
				t.Fatalf("unreadable archive in recovery inventory: %+v", row)
			}
			refs[row.Ref] = row
		}
		return refs
	}

	// Start with the incremental fixture shipped in v0.1.0, plus additive v1 fields.
	fixture, err := archive.LoadFixtureDir(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_incremental"))
	if err != nil {
		t.Fatal(err)
	}
	fixture.Manifest.Extra = map[string]json.RawMessage{"migration_note": json.RawMessage(`"released v1 history"`)}
	fixture.PullRequests[0].Extra = map[string]json.RawMessage{"migration_note": json.RawMessage(`"original discussion"`)}
	ctx := context.Background()
	st, err := gitstore.Open(ctx, dir, gitstore.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	seed, err := st.Publish(ctx, fixture, gitstore.PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}

	oldSource := newE2EMockServer(t)
	oldSource.mu.Lock()
	oldSource.repoID = github.FlexibleID(fixture.Manifest.Origin.RepositoryID)
	oldSource.ownerID = fixture.Manifest.Origin.OwnerID
	oldSource.serverTime = oldSource.serverTime.Add(10 * time.Minute)
	oldSource.mu.Unlock()
	forge(t, dir, oldSource.srv.URL, "sync")
	if git(t, dir, "rev-parse", archive.ArchiveRef+"^") != seed.TipOID {
		t.Fatal("original source did not continue the released fixture")
	}
	oldTip := git(t, dir, "rev-parse", archive.ArchiveRef)
	oldPR := git(t, dir, "show", archive.ArchiveRef+":pulls/42/record.json")
	oldManifest := git(t, dir, "show", archive.ArchiveRef+":manifest.json")
	if !strings.Contains(oldPR, "original discussion") || !strings.Contains(oldManifest, "released v1 history") {
		t.Fatal("original sync lost additive v1 fields")
	}

	newSource := newE2EMockServer(t)
	newSource.mu.Lock()
	newSource.slug = "acme/replacement"
	newSource.pullBody = "Replacement discussion before cutover"
	newSource.mu.Unlock()
	const namedBranch = "forge-history-replacement"
	const namedRef = "refs/heads/" + namedBranch
	git(t, dir, "remote", "add", "replacement", "https://github.com/acme/replacement.git")
	sourceState := captureE2ESourceState(t, dir, env)
	forge(t, dir, newSource.srv.URL, "archive", "--archive-name", "replacement", "--remote", "replacement", "--acknowledge-disclosure")
	newRoot := git(t, dir, "rev-parse", namedRef)

	oldSource.srv.Close()
	const newBody = "Replacement discussion after cutover"
	newSource.mu.Lock()
	newSource.serverTime = newSource.serverTime.Add(10 * time.Minute)
	newSource.pullBody = newBody
	newSource.mu.Unlock()
	forge(t, dir, newSource.srv.URL, "sync", "--full", "--archive-name", "replacement", "--remote", "replacement")
	if git(t, dir, "rev-parse", namedRef+"^") != newRoot || !strings.Contains(git(t, dir, "show", namedRef+":pulls/42/record.json"), newBody) {
		t.Fatal("replacement sync did not extend its own history with the updated PR")
	}
	if git(t, dir, "rev-parse", archive.ArchiveRef) != oldTip {
		t.Fatal("replacement sync changed the original archive")
	}
	newSource.srv.Close()
	assertE2ESourceState(t, sourceState, captureE2ESourceState(t, dir, env))

	expected := inventory(t, dir)
	if len(expected) != 2 || expected[archive.ArchiveRef].OID != oldTip ||
		expected[archive.ArchiveRef].Origin.RepositoryID != fixture.Manifest.Origin.RepositoryID ||
		expected[namedRef].OID != git(t, dir, "rev-parse", namedRef) ||
		expected[namedRef].Origin.RepositoryID != newSource.repoID.String() {
		t.Fatalf("wrong pre-transfer inventory: %+v", expected)
	}

	scratch := t.TempDir()
	destination := filepath.Join(scratch, "destination.git")
	git(t, scratch, "init", "--bare", "-b", "main", destination)
	git(t, dir, "tag", "-a", "archive-review", "-m", "Unshared archive review", archive.ArchiveRef)
	git(t, dir, "config", "push.followTags", "true")
	git(t, dir, "push", "--no-follow-tags", destination, "refs/heads/main:refs/heads/main", archive.ArchiveRef+":"+archive.ArchiveRef)
	incomplete := filepath.Join(scratch, "incomplete")
	git(t, scratch, "clone", "--no-local", destination, incomplete)

	git(t, dir, "push", "--no-follow-tags", destination, namedRef+":"+namedRef)
	if tags := git(t, destination, "tag", "--list"); tags != "" {
		t.Fatalf("explicit archive transfer published tags: %s", tags)
	}
	full := filepath.Join(scratch, "full")
	git(t, scratch, "clone", "--no-local", destination, full)
	if err := os.Rename(destination, filepath.Join(scratch, "offline.git")); err != nil {
		t.Fatal(err)
	}

	tracking := "refs/remotes/origin/"
	incompleteRefs := inventory(t, incomplete)
	if out := forge(t, incomplete, "", "verify"); !strings.Contains(out, "Integrity: PASS") {
		t.Fatalf("expected the default archive alone to verify: %s", out)
	}
	if len(incompleteRefs) != 1 || incompleteRefs[tracking+"forge-history"].OID != expected[archive.ArchiveRef].OID ||
		incompleteRefs[tracking+namedBranch].Ref != "" {
		t.Fatalf("expected inventory to show only the default archive: %+v", incompleteRefs)
	}

	bundle := filepath.Join(scratch, "archives.bundle")
	git(t, dir, "bundle", "create", bundle, archive.ArchiveRef, namedRef)
	restored := filepath.Join(scratch, "restored")
	git(t, scratch, "init", "-b", "main", restored)
	git(t, restored, "bundle", "verify", bundle)
	git(t, restored, "fetch", bundle, archive.ArchiveRef+":"+archive.ArchiveRef, namedRef+":"+namedRef)

	for _, recovery := range []struct {
		name, repo, prefix string
	}{
		{"full-clone", full, tracking},
		{"bundle", restored, "refs/heads/"},
	} {
		t.Run(recovery.name, func(t *testing.T) {
			actual := inventory(t, recovery.repo)
			if len(actual) != len(expected) {
				t.Fatalf("got %d archive refs, want %d", len(actual), len(expected))
			}
			for localRef, want := range expected {
				ref := recovery.prefix + strings.TrimPrefix(localRef, "refs/heads/")
				got := actual[ref]
				if got.OID != want.OID || got.Origin.RepositoryID != want.Origin.RepositoryID {
					t.Fatalf("%s: got %+v, want tip %s and repo ID %s", ref, got, want.OID, want.Origin.RepositoryID)
				}
				if out := forge(t, recovery.repo, "", "verify", "--ref", ref); !strings.Contains(out, "Integrity: PASS") {
					t.Fatalf("%s: %s", ref, out)
				}
				body := newBody
				if localRef == archive.ArchiveRef {
					body = "Closes #17."
					if git(t, recovery.repo, "show", ref+":manifest.json") != oldManifest ||
						git(t, recovery.repo, "show", ref+":pulls/42/record.json") != oldPR {
						t.Fatalf("%s changed the original manifest or record", ref)
					}
				}
				cli := forge(t, recovery.repo, "", "inspect", "--ref", ref, "pr", "42")
				plain := git(t, recovery.repo, "show", ref+":pulls/42/README.md")
				if cli != plain || !strings.Contains(cli, body) {
					t.Fatalf("%s: unexpected offline PR transcript\n%s", ref, cli)
				}
			}
		})
	}
}

func TestE2ESelectedRefBackupLostOrMovedNameAndConflictRecovery(t *testing.T) {
	dir, env := initE2ERepo(t)
	git := func(t *testing.T, repo string, args ...string) string {
		t.Helper()
		out, err := runCmd(t, repo, env, "git", args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(out)
	}
	forge := func(t *testing.T, repo, cmd string, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := runWithConfig(append([]string{cmd, "--repo-dir", repo}, args...), cliConfig{}, &out, &stderr)
		if code != 0 {
			t.Fatalf("%s %v returned %d\n%s\n%s", cmd, args, code, &out, &stderr)
		}
		return strings.TrimSpace(out.String())
	}
	ctx := context.Background()
	defaultFixture, err := archive.LoadFixtureDir(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_baseline"))
	if err != nil {
		t.Fatal(err)
	}
	namedFixture, err := archive.LoadFixtureDir(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_incremental"))
	if err != nil {
		t.Fatal(err)
	}
	stDefault, err := gitstore.Open(ctx, dir, gitstore.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stDefault.Publish(ctx, defaultFixture, gitstore.PublishOptions{AcknowledgeDisclosure: true}); err != nil {
		t.Fatal(err)
	}
	stNamed, err := gitstore.Open(ctx, dir, gitstore.OpenOptions{ArchiveName: "replacement"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stNamed.Publish(ctx, namedFixture, gitstore.PublishOptions{AcknowledgeDisclosure: true}); err != nil {
		t.Fatal(err)
	}
	sourceState := captureE2ESourceState(t, dir, env)

	const namedRef = "refs/heads/forge-history-replacement"
	var inv gitstore.ArchiveInventory
	if err := json.Unmarshal([]byte(forge(t, dir, "status", "--all", "--json")), &inv); err != nil {
		t.Fatal(err)
	}
	saved := map[string]gitstore.ArchiveRefStatus{}
	for _, row := range inv.Archives {
		saved[row.Ref] = row
	}
	if len(saved) != 2 || saved[archive.ArchiveRef].Origin == nil || saved[namedRef].Origin == nil {
		t.Fatalf("expected independent default and named inventory entries: %+v", saved)
	}
	if saved[archive.ArchiveRef].OID == saved[namedRef].OID {
		t.Fatal("expected distinct default and named archive tips")
	}

	scratch := t.TempDir()
	backups := map[string]string{}
	for _, ref := range []string{archive.ArchiveRef, namedRef} {
		bundle := filepath.Join(scratch, strings.TrimPrefix(ref, "refs/heads/")+".bundle")
		git(t, dir, "bundle", "create", bundle, ref)
		backups[ref] = bundle
	}

	// A disposable copy loses one archive name and moves the other, independent of the backups.
	lost := filepath.Join(scratch, "lost")
	git(t, scratch, "init", "-b", "main", lost)
	git(t, lost, "fetch", dir, archive.ArchiveRef+":"+archive.ArchiveRef, namedRef+":"+namedRef)
	git(t, lost, "update-ref", "-d", archive.ArchiveRef)
	git(t, lost, "update-ref", namedRef, saved[archive.ArchiveRef].OID)
	if _, err := runCmd(t, lost, env, "git", "rev-parse", "--verify", archive.ArchiveRef); err == nil {
		t.Fatal("expected lost default ref to be absent from lost copy")
	}
	if got := git(t, lost, "rev-parse", namedRef); got != saved[archive.ArchiveRef].OID {
		t.Fatalf("expected moved named ref at %s, got %s", saved[archive.ArchiveRef].OID, got)
	}

	// Conflicting destination copy must stop restore without overwriting the existing ref.
	conflict := filepath.Join(scratch, "conflict")
	git(t, scratch, "init", "-b", "main", conflict)
	git(t, conflict, "fetch", dir, "refs/heads/main:refs/heads/conflict-source")
	git(t, conflict, "update-ref", archive.ArchiveRef, git(t, conflict, "rev-parse", "refs/heads/conflict-source"))
	conflictBefore := git(t, conflict, "rev-parse", archive.ArchiveRef)
	if out, err := runCmd(t, conflict, env, "git", "fetch", backups[archive.ArchiveRef], archive.ArchiveRef+":"+archive.ArchiveRef); err == nil {
		t.Fatalf("expected non-fast-forward fetch to stop on conflicting copy:\n%s", out)
	}
	if got := git(t, conflict, "rev-parse", archive.ArchiveRef); got != conflictBefore {
		t.Fatalf("conflicting copy changed: before=%s after=%s", conflictBefore, got)
	}

	// An existing ancestor tip must not be fast-forwarded by fetching a descendant bundle
	// onto the intended name. Preserve it and restore the bundle into an unused recovery ref.
	ancestor := filepath.Join(scratch, "ancestor")
	git(t, scratch, "init", "-b", "main", ancestor)
	git(t, ancestor, "fetch", backups[archive.ArchiveRef], archive.ArchiveRef+":"+archive.ArchiveRef)
	ancestorTip := git(t, ancestor, "rev-parse", archive.ArchiveRef)
	stAncestor, err := gitstore.Open(ctx, ancestor, gitstore.OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	descendant, err := stAncestor.Publish(ctx, namedFixture, gitstore.PublishOptions{})
	if err != nil {
		t.Fatal(err)
	}
	descendantBundle := filepath.Join(scratch, "descendant.bundle")
	git(t, ancestor, "bundle", "create", descendantBundle, archive.ArchiveRef)
	git(t, ancestor, "update-ref", archive.ArchiveRef, ancestorTip)
	if out, err := runCmd(t, ancestor, env, "git", "merge-base", "--is-ancestor", ancestorTip, descendant.TipOID); err != nil {
		t.Fatalf("expected existing tip to be an ancestor of bundle tip: %v\n%s", err, out)
	}
	// Documented procedure: the existing name differs from the saved tip, so it stays put.
	if got := git(t, ancestor, "rev-parse", archive.ArchiveRef); got != ancestorTip {
		t.Fatalf("existing ancestor tip changed before restore: before=%s after=%s", ancestorTip, got)
	}
	const recoveryRef = "refs/heads/forge-history-recovery"
	git(t, ancestor, "fetch", descendantBundle, archive.ArchiveRef+":"+recoveryRef)
	if got := git(t, ancestor, "rev-parse", recoveryRef); got != descendant.TipOID {
		t.Fatalf("recovery ref tip %s, want descendant %s", got, descendant.TipOID)
	}
	if got := git(t, ancestor, "rev-parse", archive.ArchiveRef); got != ancestorTip {
		t.Fatalf("existing ancestor copy changed during recovery restore: before=%s after=%s", ancestorTip, got)
	}

	// A dangling symbolic destination passes rev-parse --verify as "absent", but fetching
	// onto it leaves the symbolic ref in place and writes its target branch.
	dangling := filepath.Join(scratch, "dangling")
	git(t, scratch, "init", "-b", "main", dangling)
	const forgedTarget = "refs/heads/forged-target"
	git(t, dangling, "symbolic-ref", archive.ArchiveRef, forgedTarget)
	if out, err := runCmd(t, dangling, env, "git", "rev-parse", "--verify", archive.ArchiveRef); err == nil {
		t.Fatalf("expected dangling symbolic ref to fail rev-parse --verify:\n%s", out)
	}
	if got := git(t, dangling, "symbolic-ref", "--quiet", archive.ArchiveRef); got != forgedTarget {
		t.Fatalf("dangling symbolic destination resolved to %s, want %s", got, forgedTarget)
	}
	git(t, dangling, "fetch", backups[archive.ArchiveRef], archive.ArchiveRef+":"+archive.ArchiveRef)
	if got := git(t, dangling, "symbolic-ref", "--quiet", archive.ArchiveRef); got != forgedTarget {
		t.Fatalf("fetch replaced symbolic destination: %s", got)
	}
	if got := git(t, dangling, "rev-parse", forgedTarget); got != saved[archive.ArchiveRef].OID {
		t.Fatalf("fetch wrote target branch %s, want %s", got, saved[archive.ArchiveRef].OID)
	}

	restored := filepath.Join(scratch, "restored")
	git(t, scratch, "init", "-b", "main", restored)
	restoredCount := 0
	for _, ref := range []string{archive.ArchiveRef, namedRef} {
		bundle := backups[ref]
		if out, err := runCmd(t, restored, env, "git", "bundle", "verify", bundle); err != nil {
			t.Fatalf("bundle verify %s: %v\n%s", ref, err, out)
		}
		git(t, restored, "fetch", bundle, ref+":"+ref)
		want := saved[ref]
		gotTip := git(t, restored, "rev-parse", ref)
		if gotTip != want.OID {
			t.Fatalf("%s restored tip %s, want %s", ref, gotTip, want.OID)
		}
		out := forge(t, restored, "verify", "--ref", ref)
		if !strings.Contains(out, "Integrity: PASS") {
			t.Fatalf("%s verify failed: %s", ref, out)
		}
		cli := forge(t, restored, "inspect", "--ref", ref, "pr", "42")
		plain := git(t, restored, "show", ref+":pulls/42/README.md")
		if cli != plain || cli == "" {
			t.Fatalf("%s transcript mismatch after restore", ref)
		}
		raw := forge(t, restored, "status", "--ref", ref, "--json")
		var status gitstore.StatusReport
		if err := json.Unmarshal([]byte(raw), &status); err != nil {
			t.Fatal(err)
		}
		if status.LocalTip != want.OID || status.Origin == nil || status.Origin.RepositoryID != want.Origin.RepositoryID {
			t.Fatalf("%s restored status mismatch: %+v", ref, status)
		}
		restoredCount++
	}
	if restoredCount != len(saved) {
		t.Fatalf("restored %d refs, want %d", restoredCount, len(saved))
	}
	assertE2ESourceState(t, sourceState, captureE2ESourceState(t, dir, env))
}
