package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/curedbylethe/hypomnema/internal/archive"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

type repoSnapshot struct {
	headRef   string
	refs      string
	indexByte []byte
	cfgBytes  []byte
	wtBytes   []byte
	archTip   string
}

func captureRepoSnapshot(t *testing.T, dir string, env []string) repoSnapshot {
	t.Helper()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(append([]string(nil), env...), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return string(out)
	}
	idx, _ := os.ReadFile(filepath.Join(dir, ".git", "index"))
	cfg, _ := os.ReadFile(filepath.Join(dir, ".git", "config"))
	wt, _ := os.ReadFile(filepath.Join(dir, "README.md"))
	return repoSnapshot{
		headRef:   run("symbolic-ref", "-q", "HEAD") + run("rev-parse", "--verify", "-q", "HEAD"),
		refs:      run("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/main"),
		indexByte: idx,
		cfgBytes:  cfg,
		wtBytes:   wt,
		archTip:   strings.TrimSpace(run("rev-parse", "--verify", "-q", "refs/heads/forge-history")),
	}
}

func assertSourceUnchanged(t *testing.T, before, after repoSnapshot) {
	t.Helper()
	if before.headRef != after.headRef {
		t.Fatalf("source HEAD changed: %q -> %q", before.headRef, after.headRef)
	}
	if before.refs != after.refs {
		t.Fatalf("source refs changed: %q -> %q", before.refs, after.refs)
	}
	if !bytes.Equal(before.indexByte, after.indexByte) {
		t.Fatal("source .git/index changed")
	}
	if !bytes.Equal(before.cfgBytes, after.cfgBytes) {
		t.Fatal("source .git/config changed")
	}
	if !bytes.Equal(before.wtBytes, after.wtBytes) {
		t.Fatal("source worktree file changed")
	}
}

func setupBaselineStore(t *testing.T, m *mockGitHub, token string) (string, []string, *gitstore.Store, string, *archive.Snapshot) {
	t.Helper()
	ctx := context.Background()
	dir, env := initTestRepo(t)
	st, err := gitstore.Open(ctx, dir, gitstore.OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewClient(ClientOptions{
		BaseURL: m.baseURL(),
		Token:   token,
		Now:     func() time.Time { return m.serverTime },
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: m.repo.FullName})
	if err != nil {
		t.Fatalf("CollectBaseline: %v", err)
	}
	empty := ""
	pub, err := st.Publish(ctx, res.Snapshot, gitstore.PublishOptions{AcknowledgeDisclosure: true, ExpectedParentOID: &empty})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	return dir, env, st, pub.TipOID, res.Snapshot
}

func TestAdversarialCappedPaginationAndWindowRecovery(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	m.perPageCap = 2

	// Create 5 comments spaced cleanly so window 1 caps at 2 items and continuation recovers the tail.
	body := "msg"
	m.issueCmts = nil
	for i := 1; i <= 5; i++ {
		ts := t0.Add(time.Duration(i*10) * time.Second).Format(time.RFC3339)
		m.issueCmts = append(m.issueCmts, IssueCommentDTO{
			ID: FlexibleID(strconv.Itoa(1000 + i)), URL: m.baseURL() + "/repos/acme/widget/issues/comments/" + strconv.Itoa(1000+i),
			HTMLURL:  "https://github.com/acme/widget/issues/17#issuecomment-" + strconv.Itoa(1000+i),
			IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", User: &ActorDTO{ID: "1001", Login: "alice", Type: "User"},
			Body: &body, CreatedAt: ts, UpdatedAt: ts,
		})
	}
	m.issues[0].Comments = 5
	m.issues[1].Comments = 0

	// Subcase (a): terminal full page with NO Link rel=next hides items 3..5 until overlapping since window runs.
	var sawContinuation atomic.Bool
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/acme/widget/issues/comments" || r.URL.Query().Get("direction") == "desc" {
			return false
		}
		if r.URL.Query().Get("since") == "" {
			// Return only first 2 items and omit Link next header (fake clean terminal full page).
			m.writeJSON(w, http.StatusOK, m.issueCmts[:2])
			return true
		}
		sawContinuation.Store(true)
		return false
	}
	dir, env := initTestRepo(t)
	st, _ := gitstore.Open(ctx, dir, gitstore.OpenOptions{Env: env})
	before := captureRepoSnapshot(t, dir, env)
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), PerPage: 2, IntraRunOverlap: 5 * time.Second, Now: func() time.Time { return m.serverTime }})
	resA, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("subcase (a) failed: %v", err)
	}
	if !sawContinuation.Load() || len(resA.Snapshot.IssueComments) != 5 || resA.Snapshot.Manifest.Coverage["issue_comments"].RecoveredGaps == 0 {
		t.Fatalf("subcase (a) failed to recover tail: cont=%t count=%d gaps=%d", sawContinuation.Load(), len(resA.Snapshot.IssueComments), resA.Snapshot.Manifest.Coverage["issue_comments"].RecoveredGaps)
	}
	empty := ""
	if _, err := st.Publish(ctx, resA.Snapshot, gitstore.PublishOptions{AcknowledgeDisclosure: true, ExpectedParentOID: &empty}); err != nil {
		t.Fatal(err)
	}
	assertSourceUnchanged(t, before, captureRepoSnapshot(t, dir, env))

	// Subcase (b): HTTP 422 on page 2 triggers overlapping continuation window and recovers tail.
	sawContinuation.Store(false)
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/acme/widget/issues/comments" || r.URL.Query().Get("direction") == "desc" {
			return false
		}
		if r.URL.Query().Get("since") == "" {
			if r.URL.Query().Get("page") == "2" {
				m.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "In order to keep the API fast, pagination limit reached"})
				return true
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/issues/comments?per_page=2&page=2&sort=updated&direction=asc>; rel="next"`, m.baseURL()))
			m.writeJSON(w, http.StatusOK, m.issueCmts[:2])
			return true
		}
		sawContinuation.Store(true)
		return false
	}
	resB, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("subcase (b) failed: %v", err)
	}
	if !sawContinuation.Load() || len(resB.Snapshot.IssueComments) != 5 || resB.Snapshot.Manifest.Coverage["issue_comments"].RecoveredGaps == 0 {
		t.Fatalf("subcase (b) failed to recover 422 tail: cont=%t count=%d gaps=%d", sawContinuation.Load(), len(resB.Snapshot.IssueComments), resB.Snapshot.Manifest.Coverage["issue_comments"].RecoveredGaps)
	}
}

func TestAdversarialEqualTimestampSaturation(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	dir, env, st, baseTip, prev := setupBaselineStore(t, m, "tok")
	before := captureRepoSnapshot(t, dir, env)

	sameTS := "2026-12-19T10:00:00Z"
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/acme/widget/issues/comments" {
			return false
		}
		if r.URL.Query().Get("direction") == "desc" {
			m.writeJSON(w, http.StatusOK, []IssueCommentDTO{{ID: "909", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", UpdatedAt: sameTS}})
			return true
		}
		if r.URL.Query().Get("page") == "2" {
			m.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "pagination limit"})
			return true
		}
		q := r.URL.Query()
		q.Set("page", "2")
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next"`, m.baseURL(), r.URL.Path, q.Encode()))
		body := "sat"
		m.writeJSON(w, http.StatusOK, []IssueCommentDTO{
			{ID: "901", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &body, CreatedAt: sameTS, UpdatedAt: sameTS},
			{ID: "902", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &body, CreatedAt: sameTS, UpdatedAt: sameTS},
		})
		return true
	}

	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", PerPage: 2, Now: func() time.Time { return m.serverTime }})
	if _, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget", Full: true}); !errors.Is(err, ErrSaturatedTimestamp) {
		t.Fatalf("expected ErrSaturatedTimestamp, got %v", err)
	}
	after := captureRepoSnapshot(t, dir, env)
	assertSourceUnchanged(t, before, after)
	if after.archTip != baseTip {
		t.Fatalf("archive tip moved on saturation failure: %s -> %s", baseTip, after.archTip)
	}
	_, _, loaded, err := st.LoadSnapshot(ctx, "")
	if err != nil || *loaded.Manifest.Coverage["issue_comments"].Checkpoint != *prev.Manifest.Coverage["issue_comments"].Checkpoint {
		t.Fatal("checkpoint changed on failed saturated sync")
	}
}

func TestAdversarialCursorPaginationAndScopeRejection(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)

	// Cursor `after=...&page=2` with no `last` link succeeds.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues" && r.URL.Query().Get("direction") != "desc" {
			if r.URL.Query().Get("after") == "cursor123" {
				m.writeJSON(w, http.StatusOK, m.issues[1:])
				return true
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s/repositories/%s/issues?state=all&per_page=100&after=cursor123&page=2>; rel="next"`, m.baseURL(), m.repo.ID))
			m.writeJSON(w, http.StatusOK, m.issues[:1])
			return true
		}
		return false
	}
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Now: func() time.Time { return m.serverTime }})
	if res, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); err != nil || len(res.Snapshot.Issues) != 1 || len(res.Snapshot.PullRequests) != 1 {
		t.Fatalf("cursor pagination failed: %v", err)
	}

	// Out-of-scope Link URL fails closed.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/labels" {
			w.Header().Set("Link", `<https://evil.example/repos/acme/widget/labels?page=2>; rel="next"`)
			m.writeJSON(w, http.StatusOK, m.labels)
			return true
		}
		return false
	}
	if _, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrPaginationScope) {
		t.Fatalf("expected ErrPaginationScope, got %v", err)
	}

	// Cycle Link URL fails closed.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/labels" {
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/labels?per_page=100>; rel="next"`, m.baseURL()))
			m.writeJSON(w, http.StatusOK, m.labels)
			return true
		}
		return false
	}
	if _, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrPaginationCycle) {
		t.Fatalf("expected ErrPaginationCycle, got %v", err)
	}
}

func TestAdversarialMutablePageMembership(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	body := "c"
	m.issueCmts = []IssueCommentDTO{
		{ID: "1", HTMLURL: "https://github.com/acme/widget/issues/17#issuecomment-1", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &body, CreatedAt: "2026-12-18T10:01:00Z", UpdatedAt: "2026-12-18T10:01:00Z"},
		{ID: "2", HTMLURL: "https://github.com/acme/widget/issues/17#issuecomment-2", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &body, CreatedAt: "2026-12-18T10:02:00Z", UpdatedAt: "2026-12-18T10:02:00Z"},
		{ID: "3", HTMLURL: "https://github.com/acme/widget/issues/17#issuecomment-3", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &body, CreatedAt: "2026-12-18T10:03:00Z", UpdatedAt: "2026-12-18T10:03:00Z"},
		{ID: "4", HTMLURL: "https://github.com/acme/widget/issues/17#issuecomment-4", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &body, CreatedAt: "2026-12-18T10:04:00Z", UpdatedAt: "2026-12-18T10:04:00Z"},
	}
	m.issues[0].Comments = 4
	m.issues[1].Comments = 0

	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), PerPage: 2, Now: func() time.Time { return m.serverTime }})
	// Simulate ABDA counterexample (item 1 updated and moves to end on page 2, skipping item 3).
	moved := m.issueCmts[0]
	moved.UpdatedAt = "2026-12-18T10:05:00Z"
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/comments" && r.URL.Query().Get("direction") != "desc" && r.URL.Query().Get("since") == "" {
			if r.URL.Query().Get("page") == "2" {
				m.writeJSON(w, http.StatusOK, []IssueCommentDTO{m.issueCmts[3], moved})
				return true
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/issues/comments?page=2>; rel="next"`, m.baseURL()))
			m.writeJSON(w, http.StatusOK, []IssueCommentDTO{m.issueCmts[0], m.issueCmts[1]})
			return true
		}
		return false
	}
	resABDA, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("CollectBaseline ABDA: %v", err)
	}
	if len(resABDA.Snapshot.IssueComments) != 4 || resABDA.Snapshot.Manifest.Coverage["issue_comments"].RecoveredGaps == 0 {
		t.Fatalf("expected ABDA mutable pagination miss repaired, got count=%d gaps=%d", len(resABDA.Snapshot.IssueComments), resABDA.Snapshot.Manifest.Coverage["issue_comments"].RecoveredGaps)
	}

	// Simulate ABDE counterexample on /issues/comments (id "3" skipped across pages), repaired via /issues/17/comments.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/comments" && r.URL.Query().Get("direction") != "desc" && r.URL.Query().Get("since") == "" {
			if r.URL.Query().Get("page") == "2" {
				m.writeJSON(w, http.StatusOK, []IssueCommentDTO{m.issueCmts[3]})
				return true
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/issues/comments?page=2>; rel="next"`, m.baseURL()))
			m.writeJSON(w, http.StatusOK, []IssueCommentDTO{m.issueCmts[0], m.issueCmts[1]})
			return true
		}
		return false
	}
	res, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("CollectBaseline: %v", err)
	}
	if len(res.Snapshot.IssueComments) != 4 || res.Snapshot.Manifest.Coverage["issue_comments"].RecoveredGaps == 0 {
		t.Fatalf("expected mutable pagination miss repaired, got count=%d gaps=%d", len(res.Snapshot.IssueComments), res.Snapshot.Manifest.Coverage["issue_comments"].RecoveredGaps)
	}
}

func TestAdversarialEditsLateArrivalsAndIndependentChildUpdates(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	_, _, st, oid1, prev := setupBaselineStore(t, m, "tok")

	// Advance clock by 2m (inside 5m overlap): old comment edited + new inline comment on untouched PR #42.
	m.serverTime = m.serverTime.Add(2 * time.Minute)
	edited := "Edited body"
	m.issueCmts[0].Body = &edited
	m.issueCmts[0].UpdatedAt = prev.Manifest.Run.Start // late arrival inside overlap window
	rcBody := "Independent child comment"
	revID := FlexibleID("303")
	line := int64(15)
	sha := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	m.reviewCmts = append(m.reviewCmts, ReviewCommentDTO{
		ID: "405", URL: m.baseURL() + "/repos/acme/widget/pulls/comments/405", HTMLURL: "https://github.com/acme/widget/pull/42#discussion_r405",
		PullRequestURL: m.baseURL() + "/repos/acme/widget/pulls/42", PullRequestReviewID: &revID,
		User: &ActorDTO{ID: "1002", Login: "bob", Type: "User"}, Body: &rcBody, Path: "main.go", DiffHunk: "@@ -1 +1 @@\n+y",
		CommitID: &sha, OriginalCommitID: &sha, Line: &line, OriginalLine: &line, CreatedAt: m.serverTime.Format(time.RFC3339), UpdatedAt: m.serverTime.Format(time.RFC3339),
	})

	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", Now: func() time.Time { return m.serverTime }})
	res, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(res.Snapshot.ReviewComments) != 2 || len(res.AffectedPRs) != 1 || res.AffectedPRs[0] != 42 {
		t.Fatalf("expected affected PR 42 refresh with 2 inline comments, got rc=%d affected=%v", len(res.Snapshot.ReviewComments), res.AffectedPRs)
	}
	foundEdited := false
	for _, ic := range res.Snapshot.IssueComments {
		if ic.ID == "201" && ic.Body != nil && *ic.Body == "Edited body" {
			foundEdited = true
		}
	}
	if !foundEdited {
		t.Fatal("expected late-arriving edited comment 201 to update")
	}
	if _, err := st.Publish(ctx, res.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid1}); err != nil {
		t.Fatal(err)
	}
}

func TestAdversarialReviewDismissalsAndPendingExclusion(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	// Add a private PENDING review and an inline comment referencing it (plus a reply).
	pBody := "secret draft review"
	pRevID := FlexibleID("999")
	pCmtID := FlexibleID("888")
	sha := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	m.reviews[42] = append(m.reviews[42], ReviewDTO{ID: pRevID, State: "PENDING", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &pBody})
	m.reviewCmts = append(m.reviewCmts,
		ReviewCommentDTO{ID: pCmtID, PullRequestURL: m.baseURL() + "/repos/acme/widget/pulls/42", PullRequestReviewID: &pRevID, User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &pBody, Path: "secret.go", DiffHunk: "@@", CommitID: &sha, CreatedAt: "2026-12-18T11:40:00Z", UpdatedAt: "2026-12-18T11:40:00Z"},
		ReviewCommentDTO{ID: "889", PullRequestURL: m.baseURL() + "/repos/acme/widget/pulls/42", InReplyToID: &pCmtID, User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &pBody, Path: "secret.go", DiffHunk: "@@", CommitID: &sha, CreatedAt: "2026-12-18T11:41:00Z", UpdatedAt: "2026-12-18T11:41:00Z"},
	)

	_, _, st, oid1, prev := setupBaselineStore(t, m, "tok")
	for _, r := range prev.Reviews {
		if r.State == "PENDING" || r.ID == "999" {
			t.Fatal("PENDING review leaked into archive")
		}
	}
	for _, rc := range prev.ReviewComments {
		if rc.ID == "888" || rc.ID == "889" {
			t.Fatalf("inline comment %s linked to PENDING review leaked into archive", rc.ID)
		}
	}

	// Dismiss review 303 without bumping PR #42 updated_at.
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	m.reviews[42][0].State = "DISMISSED"
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", Now: func() time.Time { return m.serverTime }})
	deltaRes, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("delta Sync: %v", err)
	}
	if deltaRes.Snapshot.Reviews[0].State != "APPROVED" || deltaRes.Snapshot.Manifest.Coverage["reviews"].Mode != "affected_parents" {
		t.Fatalf("expected untouched review to stay APPROVED with honest affected_parents mode, got %s/%s", deltaRes.Snapshot.Reviews[0].State, deltaRes.Snapshot.Manifest.Coverage["reviews"].Mode)
	}
	hasPartialLim := false
	for _, l := range deltaRes.Snapshot.Manifest.Limitations {
		if l == "partial_review_coverage_since_last_full" {
			hasPartialLim = true
		}
	}
	if !hasPartialLim {
		t.Fatal("expected partial_review_coverage_since_last_full limitation")
	}
	pub2, err := st.Publish(ctx, deltaRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid1})
	if err != nil {
		t.Fatal(err)
	}

	// Full sync captures the dismissed review.
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	fullRes, err := Sync(ctx, c, deltaRes.Snapshot, RunOptions{RepoSlug: "acme/widget", Full: true})
	if err != nil {
		t.Fatalf("full Sync: %v", err)
	}
	if fullRes.Snapshot.Reviews[0].State != "DISMISSED" {
		t.Fatalf("expected DISMISSED review on full sync, got %s", fullRes.Snapshot.Reviews[0].State)
	}
	if _, err := st.Publish(ctx, fullRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &pub2.TipOID}); err != nil {
		t.Fatal(err)
	}
}

func TestAdversarialAmbiguousDisappearance410And301Transfer(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	// Add a second issue #18 for transfer testing.
	body := "move me"
	m.issues = append(m.issues, IssueDTO{
		ID: "555", NodeID: "I_18", Number: 18, URL: m.baseURL() + "/repos/acme/widget/issues/18", HTMLURL: "https://github.com/acme/widget/issues/18",
		Title: "Transferred issue", Body: &body, State: "open", User: &ActorDTO{ID: "1001", Login: "alice", Type: "User"},
		CreatedAt: "2026-12-10T10:00:00Z", UpdatedAt: "2026-12-18T10:00:00Z",
	})
	_, _, st, oid1, prev := setupBaselineStore(t, m, "tok")

	// Delta absence leaves all records untouched and unconfirmed empty.
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	savedIssues := append([]IssueDTO(nil), m.issues...)
	savedLabels := append([]LabelDTO(nil), m.labels...)
	m.issues = []IssueDTO{m.issues[1]} // remove #17 and #18
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", Now: func() time.Time { return m.serverTime }})
	deltaRes, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("delta Sync: %v", err)
	}
	if len(deltaRes.Snapshot.Issues) != 2 || len(deltaRes.Snapshot.Manifest.Unconfirmed) != 0 {
		t.Fatalf("delta absence must retain silently, got iss=%d unconf=%d", len(deltaRes.Snapshot.Issues), len(deltaRes.Snapshot.Manifest.Unconfirmed))
	}

	// Full sync: #17 -> 410 deleted, #18 -> 301 transferred (no destination import), label 311 absent, comment 201 -> 404.
	m.deletedIss[17] = true
	m.movedIss[18] = m.baseURL() + "/repos/other/dest/issues/99"
	m.labels = nil
	m.issueCmts = m.issueCmts[1:] // drop comment 201 (404 probe)
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	fullRes, err := Sync(ctx, c, deltaRes.Snapshot, RunOptions{RepoSlug: "acme/widget", Full: true})
	if err != nil {
		t.Fatalf("full Sync: %v", err)
	}
	reasons := make(map[string]string)
	for _, u := range fullRes.Snapshot.Manifest.Unconfirmed {
		reasons[u.Path] = u.Reason
	}
	if reasons["issues/17/record.json"] != "provider_deleted_410" ||
		reasons["issues/18/record.json"] != "transferred" ||
		reasons["labels/311.json"] != "absent_in_full_scan" ||
		reasons["issues/17/comments/201.json"] != "probe_unavailable" {
		t.Fatalf("unexpected unconfirmed reasons: %+v", reasons)
	}

	// Non-deletion HTTP 410 on an issue with has_issues=true must classify as probe_unavailable, not provider_deleted_410.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/17" {
			m.writeJSON(w, http.StatusGone, map[string]string{"message": "not deleted; temporarily gone"})
			return true
		}
		return false
	}
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	generic410Res, err := Sync(ctx, c, deltaRes.Snapshot, RunOptions{RepoSlug: "acme/widget", Full: true})
	if err != nil {
		t.Fatalf("generic 410 full Sync: %v", err)
	}
	m.pendingHook = nil
	for _, u := range generic410Res.Snapshot.Manifest.Unconfirmed {
		if u.Path == "issues/17/record.json" && u.Reason != "probe_unavailable" {
			t.Fatalf("expected non-deletion 410 to classify as probe_unavailable, got %q", u.Reason)
		}
	}
	// Ensure destination issue #99 was never imported.
	for _, iss := range fullRes.Snapshot.Issues {
		if iss.Number == 99 {
			t.Fatal("transferred destination issue #99 must not be imported")
		}
	}
	pub2, err := st.Publish(ctx, fullRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid1})
	if err != nil {
		t.Fatal(err)
	}

	// Later reappearance clears unconfirmed.
	delete(m.deletedIss, 17)
	delete(m.movedIss, 18)
	m.issues = savedIssues
	m.issues[0].Comments = 0 // comment 201 remains absent from the current comment listing
	m.labels = savedLabels
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	reappearRes, err := Sync(ctx, c, fullRes.Snapshot, RunOptions{RepoSlug: "acme/widget", Full: true})
	if err != nil {
		t.Fatalf("reappear Sync: %v", err)
	}
	for _, u := range reappearRes.Snapshot.Manifest.Unconfirmed {
		if u.Path == "issues/17/record.json" || u.Path == "issues/18/record.json" || u.Path == "labels/311.json" {
			t.Fatalf("reappeared record remained unconfirmed: %+v", u)
		}
	}
	if _, err := st.Publish(ctx, reappearRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &pub2.TipOID}); err != nil {
		t.Fatal(err)
	}
}

func TestAdversarialPermissionReductionSSOAndFeatureDisable(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	dir, env, st, baseTip, prev := setupBaselineStore(t, m, "secret-tok")
	before := captureRepoSnapshot(t, dir, env)

	// 1. 401 auth failure.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		m.writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
		return true
	}
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "secret-tok", Now: func() time.Time { return m.serverTime }})
	if _, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("expected ErrAuthFailed, got %v", err)
	}

	// 2. Non-rate-limit 403 aborts immediately with 0 retries.
	var forbiddenCalls atomic.Int32
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		forbiddenCalls.Add(1)
		m.writeJSON(w, http.StatusForbidden, map[string]string{"message": "Resource not accessible by integration"})
		return true
	}
	if _, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrForbidden) || forbiddenCalls.Load() != 1 {
		t.Fatalf("expected single-call ErrForbidden, got err=%v calls=%d", err, forbiddenCalls.Load())
	}

	// 3. X-GitHub-SSO partial header fails closed.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("X-GitHub-SSO", "required")
		m.writeJSON(w, http.StatusOK, m.repo)
		return true
	}
	if _, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrSSORequired) {
		t.Fatalf("expected ErrSSORequired, got %v", err)
	}

	// 4. authenticated -> anonymous downgrade fails closed.
	m.pendingHook = nil
	anonClient, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Now: func() time.Time { return m.serverTime }})
	if _, err := Sync(ctx, anonClient, prev, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrAccessDowngraded) {
		t.Fatalf("expected ErrAccessDowngraded, got %v", err)
	}

	// 5. Feature flag flip true -> false hiding issues fails closed (even when GET /issues/17 returns HTTP 410).
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	m.repo.HasIssues = false
	m.deletedIss[17] = true
	m.issues = m.issues[1:] // hide issue #17
	if _, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrFeatureDisabled) {
		t.Fatalf("expected ErrFeatureDisabled even with 410 when has_issues flipped false, got %v", err)
	}

	after := captureRepoSnapshot(t, dir, env)
	assertSourceUnchanged(t, before, after)
	if after.archTip != baseTip {
		t.Fatalf("archive tip changed after failures: %s -> %s", baseTip, after.archTip)
	}
	if _, _, loaded, err := st.LoadSnapshot(ctx, ""); err != nil || *loaded.Manifest.Coverage["issues"].Checkpoint != *prev.Manifest.Coverage["issues"].Checkpoint {
		t.Fatal("archive checkpoint mutated on failed sync")
	}
}

func TestAdversarialRenameTransferAndNameReuse(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	_, _, st, oid1, prev := setupBaselineStore(t, m, "tok")
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", Now: func() time.Time { return m.serverTime }})

	// 1. Same repository_id rename preserves old slug in aliases.
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	m.repo.FullName = "acme/widget-renamed"
	renRes, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("rename Sync: %v", err)
	}
	if renRes.Origin.Slug != "acme/widget-renamed" || renRes.RenamedFrom != "acme/widget" || len(renRes.Origin.Aliases) != 1 || renRes.Origin.Aliases[0] != "acme/widget" {
		t.Fatalf("unexpected rename origin: %+v renamedFrom=%q", renRes.Origin, renRes.RenamedFrom)
	}
	pub2, err := st.Publish(ctx, renRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid1})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Owner/visibility change pauses unless AllowOwnerOrVisibilityChange.
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	m.repo.Owner.ID = "999999"
	m.repo.Visibility = "private"
	m.repo.Private = true
	if _, err := Sync(ctx, c, renRes.Snapshot, RunOptions{RepoSlug: "acme/widget-renamed"}); !errors.Is(err, gitstore.ErrReauthorizationRequired) {
		t.Fatalf("expected ErrReauthorizationRequired, got %v", err)
	}
	authRes, err := Sync(ctx, c, renRes.Snapshot, RunOptions{RepoSlug: "acme/widget-renamed", AllowOwnerOrVisibilityChange: true})
	if err != nil {
		t.Fatalf("authorized owner/vis change Sync: %v", err)
	}
	if _, err := st.Publish(ctx, authRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &pub2.TipOID, AllowOwnerOrVisibilityChange: true}); err != nil {
		t.Fatal(err)
	}

	// 3. Same slug with new repository_id is a hard stop.
	m.repo.ID = "777777777"
	if _, err := Sync(ctx, c, authRes.Snapshot, RunOptions{RepoSlug: "acme/widget-renamed", AllowOwnerOrVisibilityChange: true}); !errors.Is(err, gitstore.ErrOriginMismatch) {
		t.Fatalf("expected ErrOriginMismatch on new repository_id, got %v", err)
	}
}

func TestAdversarialNewlyEnabledFamilyAndDisabledIssues(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	// Simulate git/git: has_issues=false while /issues returns PR markers and comments work.
	m.repo.HasIssues = false
	m.issues = m.issues[1:] // keep PR #42 marker only
	m.issueCmts = m.issueCmts[1:]
	// Remove review_id references for initial reviews-excluded baseline.
	m.reviewCmts[0].PullRequestReviewID = nil

	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", Now: func() time.Time { return m.serverTime }})
	baseRes, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget", ExcludeFamilies: []string{"reviews"}})
	if err != nil {
		t.Fatalf("baseline with excluded reviews and has_issues=false: %v", err)
	}
	if baseRes.Snapshot.Manifest.Coverage["reviews"].Mode != "excluded" || len(baseRes.Snapshot.Reviews) != 0 {
		t.Fatalf("expected reviews excluded, got %+v", baseRes.Snapshot.Manifest.Coverage["reviews"])
	}
	if len(baseRes.Snapshot.PullRequests) != 1 || len(baseRes.Snapshot.IssueComments) != 1 {
		t.Fatalf("expected PR and PR comment collected even with has_issues=false")
	}

	// Next incremental sync enables reviews -> must automatically backfill all known PR reviews!
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	syncRes, err := Sync(ctx, c, baseRes.Snapshot, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("sync enabling reviews: %v", err)
	}
	if syncRes.Snapshot.Manifest.Coverage["reviews"].Mode != "full" || len(syncRes.Snapshot.Reviews) != 1 {
		t.Fatalf("expected full reviews backfill, got mode=%s count=%d", syncRes.Snapshot.Manifest.Coverage["reviews"].Mode, len(syncRes.Snapshot.Reviews))
	}
}

func TestAdversarialRejectsNonArrayRESTPages(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)

	// Null labels page must not be accepted as an empty successful baseline.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/labels" {
			m.writeJSON(w, http.StatusOK, nil)
			return true
		}
		return false
	}
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Now: func() time.Time { return m.serverTime }})
	if _, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); err == nil || !strings.Contains(err.Error(), "expected JSON array page") {
		t.Fatalf("expected non-array labels page rejection, got %v", err)
	}

	// Null updated-stream page must also be rejected.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/comments" && r.URL.Query().Get("direction") != "desc" {
			m.writeJSON(w, http.StatusOK, nil)
			return true
		}
		return false
	}
	if _, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); err == nil || !strings.Contains(err.Error(), "expected JSON array page") {
		t.Fatalf("expected non-array updated-stream page rejection, got %v", err)
	}

	// Null descending probe page must be rejected when cap detection invokes it.
	c2, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), PerPage: 2, Now: func() time.Time { return m.serverTime }})
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/acme/widget/issues/comments" {
			return false
		}
		if r.URL.Query().Get("direction") == "desc" {
			m.writeJSON(w, http.StatusOK, nil)
			return true
		}
		if r.URL.Query().Get("since") == "" {
			m.writeJSON(w, http.StatusOK, m.issueCmts[:2])
			return true
		}
		return false
	}
	if _, err := CollectBaseline(ctx, c2, RunOptions{RepoSlug: "acme/widget"}); err == nil || !strings.Contains(err.Error(), "expected JSON array page") {
		t.Fatalf("expected non-array descending probe rejection, got %v", err)
	}
}

func TestAdversarialBoundaryTimestampTieVerification(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	sameTS := "2026-12-18T10:00:00Z"
	body := "tie"
	m.labels = nil
	m.milestones = nil
	m.pulls = nil
	m.issueCmts = nil
	m.reviews = map[int64][]ReviewDTO{}
	m.reviewCmts = nil
	m.issues = []IssueDTO{
		{ID: "9001", Number: 17, URL: m.baseURL() + "/repos/acme/widget/issues/17", Title: "one", Body: &body, State: "open", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, CreatedAt: sameTS, UpdatedAt: sameTS},
		{ID: "9002", Number: 18, URL: m.baseURL() + "/repos/acme/widget/issues/18", Title: "two", Body: &body, State: "open", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, CreatedAt: sameTS, UpdatedAt: sameTS},
		{ID: "9003", Number: 19, URL: m.baseURL() + "/repos/acme/widget/issues/19", Title: "three", Body: &body, State: "open", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, CreatedAt: sameTS, UpdatedAt: sameTS},
	}

	// Ascending page is capped to two tied records; descending probe returns an already-seen tie.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/acme/widget/issues" {
			return false
		}
		if r.URL.Query().Get("direction") == "desc" {
			m.writeJSON(w, http.StatusOK, []IssueDTO{m.issues[0]})
			return true
		}
		if r.URL.Query().Get("since") == "" {
			m.writeJSON(w, http.StatusOK, m.issues[:2])
			return true
		}
		return false
	}
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), PerPage: 2, Now: func() time.Time { return m.serverTime }})
	res, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("expected boundary tie recovery, got %v", err)
	}
	if len(res.Snapshot.Issues) != 3 {
		t.Fatalf("expected all 3 tied boundary issues recovered, got %d", len(res.Snapshot.Issues))
	}

	// Capped boundary verification pages stay fail-closed even when the descending probe finds only a known tie.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/acme/widget/issues" {
			return false
		}
		if r.URL.Query().Get("direction") == "desc" {
			m.writeJSON(w, http.StatusOK, []IssueDTO{m.issues[0]})
			return true
		}
		m.writeJSON(w, http.StatusOK, m.issues[:2])
		return true
	}
	if _, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrSaturatedTimestamp) {
		t.Fatalf("expected ambiguous capped boundary verification to fail closed, got %v", err)
	}
}

func TestAdversarialZeroOverlapExclusiveSinceBoundary(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	_, _, _, _, prev := setupBaselineStore(t, m, "tok")
	checkpoint, err := time.Parse(time.RFC3339, *prev.Manifest.Coverage["issues"].Checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	body := "late"
	m.issues = append(m.issues, IssueDTO{
		ID: "9011", Number: 60, URL: m.baseURL() + "/repos/acme/widget/issues/60",
		Title: "Late at checkpoint", Body: &body, State: "open",
		User:      &ActorDTO{ID: "1", Login: "a", Type: "User"},
		CreatedAt: checkpoint.Format(time.RFC3339), UpdatedAt: checkpoint.Format(time.RFC3339),
	})
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", Now: func() time.Time { return m.serverTime }})
	res, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget", OverlapSeconds: 0, OverlapSecondsSet: true})
	if err != nil {
		t.Fatalf("zero-overlap sync: %v", err)
	}
	found := false
	for _, iss := range res.Snapshot.Issues {
		if iss.Number == 60 {
			found = true
		}
	}
	if !found {
		t.Fatal("zero-overlap sync missed issue updated at the inclusive checkpoint boundary")
	}
	if from := res.Snapshot.Manifest.Coverage["issues"].From; from == nil || *from != checkpoint.Add(-time.Second).Format(time.RFC3339) {
		t.Fatalf("expected since one second before zero-overlap checkpoint, got %v", from)
	}
}

func TestAdversarialExcludedPullsStillScansKnownPRReviews(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	_, _, _, _, prev := setupBaselineStore(t, m, "tok")
	body := "Another review"
	rv := m.reviews[42][0]
	rv.ID = "304"
	rv.URL = m.baseURL() + "/repos/acme/widget/pulls/42/reviews/304"
	rv.HTMLURL = "https://github.com/acme/widget/pull/42#pullrequestreview-304"
	rv.State = "COMMENTED"
	rv.Body = &body
	m.reviews[42] = append(m.reviews[42], rv)
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", Now: func() time.Time { return m.serverTime }})
	res, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget", Full: true, ExcludeFamilies: []string{"pulls"}})
	if err != nil {
		t.Fatalf("full sync with excluded pulls: %v", err)
	}
	if res.Snapshot.Manifest.Coverage["pulls"].Mode != "excluded" {
		t.Fatalf("expected pulls excluded, got %s", res.Snapshot.Manifest.Coverage["pulls"].Mode)
	}
	if res.Snapshot.Manifest.Coverage["reviews"].Mode != "full" || len(res.Snapshot.Reviews) != 2 {
		t.Fatalf("expected full review scan of known PR reviews, got mode=%s count=%d", res.Snapshot.Manifest.Coverage["reviews"].Mode, len(res.Snapshot.Reviews))
	}
	found := false
	for _, r := range res.Snapshot.Reviews {
		if r.ID == "304" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected newly submitted review to be captured with pulls excluded")
	}
}

func TestAdversarialFeatureEnableBackfillAndMidRunFlagAbort(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	// Initial baseline has Issues disabled, with only the PR marker/comment visible.
	m.repo.HasIssues = false
	m.issues = m.issues[1:]
	m.issueCmts = m.issueCmts[1:]

	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", Now: func() time.Time { return m.serverTime }})
	base, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	if base.Snapshot.Manifest.Access.Features.HasIssues {
		t.Fatal("expected has_issues=false in baseline")
	}

	// Enable Issues and add a backdated issue with a comment older than the checkpoint.
	m.repo.HasIssues = true
	oldBody := "old issue"
	oldTS := "2026-12-17T09:00:00Z"
	m.issues = append(m.issues, IssueDTO{
		ID: "9010", Number: 60, URL: m.baseURL() + "/repos/acme/widget/issues/60", Title: "Backfilled", Body: &oldBody,
		State: "open", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, CreatedAt: oldTS, UpdatedAt: oldTS, Comments: 1,
	})
	m.issueCmts = append(m.issueCmts, IssueCommentDTO{
		ID: "9040", URL: m.baseURL() + "/repos/acme/widget/issues/comments/9040",
		HTMLURL:  "https://github.com/acme/widget/issues/60#issuecomment-9040",
		IssueURL: m.baseURL() + "/repos/acme/widget/issues/60", Body: &oldBody,
		User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, CreatedAt: oldTS, UpdatedAt: oldTS,
	})
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	syncRes, err := Sync(ctx, c, base.Snapshot, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("sync after enabling issues: %v", err)
	}
	if syncRes.Snapshot.Manifest.Coverage["issues"].Mode != "full" || syncRes.Snapshot.Manifest.Coverage["issue_comments"].Mode != "full" {
		t.Fatalf("expected full backfill when issues enabled, got issues=%s comments=%s",
			syncRes.Snapshot.Manifest.Coverage["issues"].Mode, syncRes.Snapshot.Manifest.Coverage["issue_comments"].Mode)
	}
	foundIssue, foundComment := false, false
	for _, iss := range syncRes.Snapshot.Issues {
		if iss.Number == 60 {
			foundIssue = true
		}
	}
	for _, cmt := range syncRes.Snapshot.IssueComments {
		if cmt.ID == "9040" {
			foundComment = true
		}
	}
	if !foundIssue || !foundComment {
		t.Fatalf("expected backdated issue and comment backfilled, issue=%t comment=%t", foundIssue, foundComment)
	}

	// Mid-run feature flag change must abort before publishing so the next run observes the transition.
	m2 := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m2)
	c3, _ := NewClient(ClientOptions{BaseURL: m2.baseURL(), Token: "tok", Now: func() time.Time { return m2.serverTime }})
	prev2, err := CollectBaseline(ctx, c3, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	m2.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues" {
			m2.repo.HasIssues = false
		}
		return false
	}
	m2.serverTime = m2.serverTime.Add(5 * time.Minute)
	if _, err := Sync(ctx, c3, prev2.Snapshot, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrFeatureFlagsChanged) {
		t.Fatalf("expected ErrFeatureFlagsChanged on mid-run feature flip, got %v", err)
	}
}

func TestAdversarialAbsentPRReviewsRouteThroughReconcile(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	_, _, st, oid1, prev := setupBaselineStore(t, m, "tok")
	savedPulls := append([]PullRequestDTO(nil), m.pulls...)

	// Archived PR disappears from current lists and its review endpoint 404s.
	m.pulls = nil
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/pulls/42/reviews" {
			m.writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
			return true
		}
		return false
	}
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", Now: func() time.Time { return m.serverTime }})
	fullRes, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget", Full: true})
	if err != nil {
		t.Fatalf("absent PR full sync must probe rather than abort: %v", err)
	}
	found := false
	for _, u := range fullRes.Snapshot.Manifest.Unconfirmed {
		if u.Path == "pulls/42/record.json" && u.Reason == "probe_unavailable" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected pulls/42 probe_unavailable, got %+v", fullRes.Snapshot.Manifest.Unconfirmed)
	}
	if _, err := st.Publish(ctx, fullRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid1}); err != nil {
		t.Fatal(err)
	}

	// An observed PR whose review retrieval fails must still abort.
	m.pulls = savedPulls
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/pulls/42/reviews" {
			m.writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
			return true
		}
		return false
	}
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	if _, err := Sync(ctx, c, fullRes.Snapshot, RunOptions{RepoSlug: "acme/widget", Full: true}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for observed PR review scan, got %v", err)
	}
}

func TestAdversarialPerParentCommentRepairDeficit(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	body := "c"
	m.issues[0].Comments = 4
	m.issues[1].Comments = 0
	var all []IssueCommentDTO
	for i := 1; i <= 4; i++ {
		ts := fmt.Sprintf("2026-12-18T10:0%d:00Z", i)
		id := strconv.Itoa(i)
		all = append(all, IssueCommentDTO{
			ID: FlexibleID(id), URL: m.baseURL() + "/repos/acme/widget/issues/comments/" + id,
			HTMLURL:  "https://github.com/acme/widget/issues/17#issuecomment-" + id,
			IssueURL: m.baseURL() + "/repos/acme/widget/issues/17",
			User:     &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &body, CreatedAt: ts, UpdatedAt: ts,
		})
	}
	m.issueCmts = all
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/comments" && r.URL.Query().Get("direction") != "desc" {
			m.writeJSON(w, http.StatusOK, all[:3])
			return true
		}
		if r.URL.Path == "/repos/acme/widget/issues/17/comments" {
			m.writeJSON(w, http.StatusOK, all[:3])
			return true
		}
		return false
	}
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), PerPage: 10, Now: func() time.Time { return m.serverTime }})
	if _, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrPaginationTruncated) {
		t.Fatalf("expected fail-closed deficit error after repair, got %v", err)
	}

	// If the refreshed expected count explains the deficit, the scan may complete.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/comments" && r.URL.Query().Get("direction") != "desc" {
			m.writeJSON(w, http.StatusOK, all[:3])
			return true
		}
		if r.URL.Path == "/repos/acme/widget/issues/17/comments" {
			m.writeJSON(w, http.StatusOK, all[:3])
			return true
		}
		if r.URL.Path == "/repos/acme/widget/issues/17" {
			dto := m.issues[0]
			dto.Comments = 3
			m.writeJSON(w, http.StatusOK, dto)
			return true
		}
		return false
	}
	res, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("expected refreshed count to permit completion: %v", err)
	}
	if len(res.Snapshot.IssueComments) != 3 {
		t.Fatalf("expected 3 collected comments, got %d", len(res.Snapshot.IssueComments))
	}

	// Invalid point refreshes cannot release a known deficit.
	badRefreshes := []struct {
		name    string
		payload any
	}{
		{name: "null", payload: nil},
		{name: "missing comments", payload: map[string]any{"id": "9007199254740993123", "number": 17}},
		{name: "wrong parent", payload: map[string]any{"id": "999", "number": 17, "comments": 0}},
		{name: "negative comments", payload: map[string]any{"id": "9007199254740993123", "number": 17, "comments": -1}},
	}
	for _, tc := range badRefreshes {
		m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/repos/acme/widget/issues/comments" && r.URL.Query().Get("direction") != "desc" {
				m.writeJSON(w, http.StatusOK, all[:3])
				return true
			}
			if r.URL.Path == "/repos/acme/widget/issues/17/comments" {
				m.writeJSON(w, http.StatusOK, all[:3])
				return true
			}
			if r.URL.Path == "/repos/acme/widget/issues/17" {
				m.writeJSON(w, http.StatusOK, tc.payload)
				return true
			}
			return false
		}
		if _, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); err == nil {
			t.Fatalf("%s parent refresh must fail closed, got success", tc.name)
		}
	}
}

func TestAdversarialCatchUpHonorsCapDetection(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	body := "c"
	old3TS := "2026-12-18T11:30:00Z"
	m.issueCmts = append(m.issueCmts, IssueCommentDTO{
		ID: "203", URL: m.baseURL() + "/repos/acme/widget/issues/comments/203",
		HTMLURL:  "https://github.com/acme/widget/issues/17#issuecomment-203",
		IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", Body: &body,
		User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, CreatedAt: old3TS, UpdatedAt: old3TS,
	})
	m.issues[0].Comments = 2
	dir, env, st, baseTip, prev := setupBaselineStore(t, m, "tok")
	before := captureRepoSnapshot(t, dir, env)

	m.serverTime = m.serverTime.Add(10 * time.Minute)
	runStart := m.serverTime
	overlapTS := func(offset time.Duration) string { return runStart.Add(-offset).Format(time.RFC3339) }
	overlap := []IssueCommentDTO{
		{ID: "888", URL: m.baseURL() + "/repos/acme/widget/issues/comments/888", HTMLURL: "https://github.com/acme/widget/issues/17#issuecomment-888", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", Body: &body, User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, CreatedAt: overlapTS(4 * time.Minute), UpdatedAt: overlapTS(4 * time.Minute)},
		{ID: "889", URL: m.baseURL() + "/repos/acme/widget/issues/comments/889", HTMLURL: "https://github.com/acme/widget/issues/17#issuecomment-889", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", Body: &body, User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, CreatedAt: overlapTS(3 * time.Minute), UpdatedAt: overlapTS(3 * time.Minute)},
	}
	late := IssueCommentDTO{ID: "999", URL: m.baseURL() + "/repos/acme/widget/issues/comments/999", HTMLURL: "https://github.com/acme/widget/issues/17#issuecomment-999", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", Body: &body, User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, CreatedAt: overlapTS(2 * time.Minute), UpdatedAt: overlapTS(2 * time.Minute)}
	m.issueCmts = append(m.issueCmts, overlap...)
	m.issueCmts = append(m.issueCmts, late)

	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/acme/widget/issues/comments" {
			return false
		}
		if r.URL.Query().Get("direction") == "desc" {
			m.writeJSON(w, http.StatusOK, []IssueCommentDTO{late})
			return true
		}
		if r.URL.Query().Get("since") != "" {
			// Catch-up responses are silently capped to one full page, hiding the late record.
			m.writeJSON(w, http.StatusOK, overlap)
			return true
		}
		if r.URL.Query().Get("page") == "2" {
			m.writeJSON(w, http.StatusOK, m.issueCmts[2:3])
			return true
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/issues/comments?page=2>; rel="next"`, m.baseURL()))
		m.writeJSON(w, http.StatusOK, m.issueCmts[:2])
		return true
	}
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", PerPage: 2, Now: func() time.Time { return m.serverTime }})
	if _, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget", Full: true}); !errors.Is(err, ErrSaturatedTimestamp) {
		t.Fatalf("expected catch-up cap detection failure, got %v", err)
	}
	after := captureRepoSnapshot(t, dir, env)
	assertSourceUnchanged(t, before, after)
	if after.archTip != baseTip {
		t.Fatalf("archive tip moved on catch-up cap failure: %s -> %s", baseTip, after.archTip)
	}
	_, _, loaded, err := st.LoadSnapshot(ctx, "")
	if err != nil || *loaded.Manifest.Coverage["issue_comments"].Checkpoint != *prev.Manifest.Coverage["issue_comments"].Checkpoint {
		t.Fatal("checkpoint changed on catch-up cap failure")
	}
}

func TestAdversarialRateLimitsRetriesCancellationAndConcurrentTip(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	dir, env, st, oid1, prev := setupBaselineStore(t, m, "tok")
	before := captureRepoSnapshot(t, dir, env)

	// 1. Rate-limit exhaustion aborts cleanly with zero sleeps beyond mock.
	var sleeps int
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Retry-After", "5")
		m.writeJSON(w, http.StatusTooManyRequests, map[string]string{"message": "secondary rate limit"})
		return true
	}
	c, _ := NewClient(ClientOptions{
		BaseURL:           m.baseURL(),
		Token:             "tok",
		MaxRateLimitWaits: 2,
		Now:               func() time.Time { return m.serverTime },
		Sleep: func(context.Context, time.Duration) error {
			sleeps++
			return nil
		},
	})
	if _, err := Sync(ctx, c, prev, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrRateLimitExhausted) || sleeps != 2 {
		t.Fatalf("expected ErrRateLimitExhausted after 2 waits, got err=%v sleeps=%d", err, sleeps)
	}

	// 2. Context cancellation during sync stops cleanly without touching tip.
	cctx, cancel := context.WithCancel(ctx)
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues" {
			cancel()
		}
		return false
	}
	c2, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "tok", Now: func() time.Time { return m.serverTime }})
	if _, err := Sync(cctx, c2, prev, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	after := captureRepoSnapshot(t, dir, env)
	assertSourceUnchanged(t, before, after)
	if after.archTip != oid1 {
		t.Fatal("archive tip changed after rate-limit exhaustion/cancellation")
	}

	// 3. Concurrent writer advances archive tip mid-sync -> ExpectedParentOID fails closed.
	m.pendingHook = nil
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	writerARes, err := Sync(ctx, c2, prev, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	// Writer B commits first.
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	writerBRes, err := Sync(ctx, c2, prev, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	pubB, err := st.Publish(ctx, writerBRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid1})
	if err != nil {
		t.Fatalf("writer B publish failed: %v", err)
	}
	// Writer A attempts to publish stale snapshot pinned to oid1.
	if _, err := st.Publish(ctx, writerARes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid1}); !errors.Is(err, gitstore.ErrConcurrentModification) {
		t.Fatalf("expected ErrConcurrentModification for stale writer A, got %v", err)
	}
	_, tipNow, _, err := st.LoadSnapshot(ctx, "")
	if err != nil || tipNow != pubB.TipOID {
		t.Fatalf("expected writer B tip preserved (%s), got %s", pubB.TipOID, tipNow)
	}
}

func TestAdversarialPRSchemaParityPatchPreservationAndAdditiveFields(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	// Inject detail-only volatile fields in PR detail responses and verify they are omitted from canonical schema (D-4).
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/pulls/42" {
			raw, _ := json.Marshal(m.pulls[0])
			var obj map[string]any
			_ = json.Unmarshal(raw, &obj)
			obj["merged"] = true
			obj["merged_by"] = map[string]any{"id": 1, "login": "carol", "type": "User"}
			obj["mergeable"] = true
			obj["mergeable_state"] = "clean"
			obj["rebaseable"] = true
			obj["additions"] = 10
			obj["deletions"] = 2
			obj["changed_files"] = 1
			m.writeJSON(w, http.StatusOK, obj)
			return true
		}
		return false
	}

	dir, env, st, oid1, base := setupBaselineStore(t, m, "super-secret-token-xyz")
	// Add additive unknown field and a valid patch artifact to the stored snapshot.
	patchBytes := []byte("From abc Mon Sep 17 00:00:00 2001\nSubject: test\n")
	sum := sha256.Sum256(patchBytes)
	base.Manifest.Extra = map[string]json.RawMessage{"x_manifest_future": json.RawMessage(`"keep"`)}
	base.PullRequests[0].Extra = map[string]json.RawMessage{"x_pr_future": json.RawMessage(`123`)}
	base.PullRequests[0].Provider.Patch = &archive.PatchArtifact{
		Path: archive.PullPatchPath(42), MediaType: "application/vnd.github.patch",
		BaseSHA: base.PullRequests[0].Base.SHA, HeadSHA: base.PullRequests[0].Head.SHA,
		ObservedAt: "2026-12-18T12:00:00Z", ByteLength: int64(len(patchBytes)),
		SHA256: hex.EncodeToString(sum[:]), State: "current",
	}
	base.Patches = map[int64][]byte{42: patchBytes}
	cov := base.Manifest.Coverage["patches"]
	cov.Mode = "full"
	cov.LastFull = strPtr("2026-12-18T12:00:00Z")
	cov.ExclusionReason = nil
	cov.Stored = 1
	base.Manifest.Coverage["patches"] = cov
	pub2, err := st.Publish(ctx, base, gitstore.PublishOptions{ExpectedParentOID: &oid1})
	if err != nil {
		t.Fatalf("publish with additive+patch: %v", err)
	}

	// Move PR #42 head SHA -> sync must refresh PR, omit volatile detail keys, preserve Extra fields, and mark patch stale.
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	m.pulls[0].Head.SHA = "dddddddddddddddddddddddddddddddddddddddd"
	m.pulls[0].UpdatedAt = m.serverTime.Format(time.RFC3339)
	m.issues[1].UpdatedAt = m.serverTime.Format(time.RFC3339)
	c, _ := NewClient(ClientOptions{BaseURL: m.baseURL(), Token: "super-secret-token-xyz", Now: func() time.Time { return m.serverTime }})
	syncRes, err := Sync(ctx, c, base, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("sync after head move: %v", err)
	}
	pr := syncRes.Snapshot.PullRequests[0]
	if pr.Provider.Patch == nil || pr.Provider.Patch.State != "stale" {
		t.Fatalf("expected existing patch retained and marked stale, got %+v", pr.Provider.Patch)
	}
	if _, ok := pr.Extra["x_pr_future"]; !ok {
		t.Fatal("expected PR unknown additive field preserved")
	}
	if _, ok := syncRes.Snapshot.Manifest.Extra["x_manifest_future"]; !ok {
		t.Fatal("expected manifest unknown additive field preserved")
	}
	if _, err := st.Publish(ctx, syncRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &pub2.TipOID}); err != nil {
		t.Fatalf("publish synced snapshot: %v", err)
	}

	// Ensure volatile detail keys and token never appear in stored canonical JSON or Git history.
	rawPR, err := st.ReadFile(ctx, "", archive.PullRecordPath(42))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"merged_by"`, `"mergeable"`, `"additions"`, `"deletions"`, "super-secret-token-xyz"} {
		if strings.Contains(string(rawPR), forbidden) {
			t.Fatalf("forbidden field/secret %s appeared in canonical PR JSON", forbidden)
		}
	}
	cmd := exec.Command("git", "grep", "-F", "super-secret-token-xyz", "refs/heads/forge-history")
	cmd.Dir = dir
	cmd.Env = append(append([]string(nil), env...), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("token leaked into archive branch: %s", string(out))
	}
}

func TestAdversarialConflictResolutionIDMismatchAndIssueSameSecond(t *testing.T) {
	ctx := context.Background()
	type rec struct {
		ID      string `json:"id"`
		Updated string `json:"updated"`
		Body    string `json:"body"`
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-GitHub-Api-Version-Selected", PinnedAPIVersion)
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(`[{"id":"1","updated":"2026-12-19T10:00:00Z","body":"v2"}]`))
			return
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/issues/comments?page=2>; rel="next"`, srv.URL))
		_, _ = w.Write([]byte(`[{"id":"1","updated":"2026-12-19T10:00:00Z","body":"v1"}]`))
	}))
	defer srv.Close()

	c, err := NewClient(ClientOptions{BaseURL: srv.URL, PerPage: 10})
	if err != nil {
		t.Fatal(err)
	}
	_, err = paginateUpdatedStream(ctx, c, StreamOptions[rec]{
		Family:        "issue_comments",
		InitialURL:    srv.URL + "/repos/acme/widget/issues/comments?sort=updated&direction=asc",
		RepoID:        "1",
		CanonicalSlug: "acme/widget",
		BuildWindowURL: func(time.Time) string {
			return srv.URL + "/repos/acme/widget/issues/comments"
		},
		ItemID:        func(r rec) string { return r.ID },
		ItemUpdatedAt: func(r rec) (time.Time, error) { return time.Parse(time.RFC3339, r.Updated) },
		ItemDigest:    func(r rec) (string, error) { return canonicalDigest(r) },
		ResolveConflict: func(context.Context, rec) (rec, bool, error) {
			return rec{ID: "999", Updated: "2026-12-19T10:00:00Z", Body: "wrong"}, true, nil
		},
	})
	if !errors.Is(err, ErrConflictingRecord) || !strings.Contains(err.Error(), "mismatched id") {
		t.Fatalf("expected ErrConflictingRecord mismatched id, got %v", err)
	}

	// Verify collectIssues resolves a same-second update via GET /issues/{N}.
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	orig := m.issues[0]
	dup := orig
	dupBody := "updated-same-second"
	dup.Body = &dupBody
	var detailCalls atomic.Int32
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/repos/acme/widget/issues" && r.URL.Query().Get("since") == "" && r.URL.Query().Get("page") == "":
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/issues?page=2>; rel="next"`, m.baseURL()))
			m.writeJSON(w, http.StatusOK, []IssueDTO{orig})
			return true
		case r.URL.Path == "/repos/acme/widget/issues" && r.URL.Query().Get("page") == "2":
			m.writeJSON(w, http.StatusOK, []IssueDTO{dup})
			return true
		case r.URL.Path == "/repos/acme/widget/issues" && r.URL.Query().Get("since") != "":
			m.writeJSON(w, http.StatusOK, []IssueDTO{})
			return true
		case r.URL.Path == "/repos/acme/widget/issues/17":
			detailCalls.Add(1)
			m.writeJSON(w, http.StatusOK, dup)
			return true
		}
		return false
	}
	client, err := NewClient(ClientOptions{
		BaseURL: m.baseURL(),
		Now:     func() time.Time { return m.serverTime },
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := CollectBaseline(ctx, client, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("CollectBaseline same-second issue conflict: %v", err)
	}
	if detailCalls.Load() != 1 {
		t.Fatalf("expected 1 GET /issues/17 conflict resolution call, got %d", detailCalls.Load())
	}
	if len(res.Snapshot.Issues) != 1 || res.Snapshot.Issues[0].Body == nil || *res.Snapshot.Issues[0].Body != dupBody {
		t.Fatalf("expected resolved body %q, got %+v", dupBody, res.Snapshot.Issues)
	}
}

func TestAdversarialStaleCommentCounterTimelineCorroboration(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)
	m.issues[0].Comments = 6
	m.issues[1].Comments = 0
	m.issueCmts = nil

	hasLim := func(s *archive.Snapshot, want string) bool {
		for _, l := range s.Manifest.Limitations {
			if l == want {
				return true
			}
		}
		return false
	}

	// (a) Stale counter corroborated by empty non-capped /comments and /timeline succeeds with explicit limitation.
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/17/timeline" {
			m.writeJSON(w, http.StatusOK, []map[string]any{{"event": "closed"}})
			return true
		}
		return false
	}
	c, err := NewClient(ClientOptions{BaseURL: m.baseURL(), PerPage: 10, Now: func() time.Time { return m.serverTime }})
	if err != nil {
		t.Fatal(err)
	}
	baseRes, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("expected stale counter corroborated by timeline to succeed, got %v", err)
	}
	if !hasLim(baseRes.Snapshot, "provider_comment_count_discrepancy") {
		t.Fatalf("expected provider_comment_count_discrepancy limitation, got %v", baseRes.Snapshot.Manifest.Limitations)
	}

	// Limitation carries across incremental sync and clears on a clean full sync.
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	incRes, err := Sync(ctx, c, baseRes.Snapshot, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("incremental sync: %v", err)
	}
	if !hasLim(incRes.Snapshot, "provider_comment_count_discrepancy") {
		t.Fatalf("expected limitation carried across incremental sync, got %v", incRes.Snapshot.Manifest.Limitations)
	}
	m.issues[0].Comments = 0
	m.serverTime = m.serverTime.Add(5 * time.Minute)
	cleanFull, err := Sync(ctx, c, incRes.Snapshot, RunOptions{RepoSlug: "acme/widget", Full: true})
	if err != nil {
		t.Fatalf("clean full sync: %v", err)
	}
	if hasLim(cleanFull.Snapshot, "provider_comment_count_discrepancy") {
		t.Fatalf("expected limitation cleared on clean full sync, got %v", cleanFull.Snapshot.Manifest.Limitations)
	}

	// (b) Missing comment exposed on /timeline fails closed with ErrPaginationTruncated.
	m.issues[0].Comments = 1
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/17/timeline" {
			m.writeJSON(w, http.StatusOK, []map[string]any{{"event": "commented", "id": 99999}})
			return true
		}
		return false
	}
	if _, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrPaginationTruncated) {
		t.Fatalf("expected ErrPaginationTruncated when timeline exposes missing comment, got %v", err)
	}

	// (c) Capped terminal /timeline page fails closed with ErrPaginationTruncated.
	cSmall, err := NewClient(ClientOptions{BaseURL: m.baseURL(), PerPage: 2, Now: func() time.Time { return m.serverTime }})
	if err != nil {
		t.Fatal(err)
	}
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/17/timeline" {
			m.writeJSON(w, http.StatusOK, []map[string]any{{"event": "labeled"}, {"event": "closed"}})
			return true
		}
		return false
	}
	if _, err := CollectBaseline(ctx, cSmall, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrPaginationTruncated) {
		t.Fatalf("expected ErrPaginationTruncated on capped timeline page, got %v", err)
	}

	// (c2) Capped terminal /issues/{N}/comments page fails closed even if /timeline is empty.
	body := "c"
	m.issues[0].Comments = 3
	two := []IssueCommentDTO{
		{ID: "1", URL: m.baseURL() + "/repos/acme/widget/issues/comments/1", HTMLURL: "https://github.com/acme/widget/issues/17#issuecomment-1", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &body, CreatedAt: "2026-12-18T10:00:00Z", UpdatedAt: "2026-12-18T10:00:00Z"},
		{ID: "2", URL: m.baseURL() + "/repos/acme/widget/issues/comments/2", HTMLURL: "https://github.com/acme/widget/issues/17#issuecomment-2", IssueURL: m.baseURL() + "/repos/acme/widget/issues/17", User: &ActorDTO{ID: "1", Login: "a", Type: "User"}, Body: &body, CreatedAt: "2026-12-18T10:01:00Z", UpdatedAt: "2026-12-18T10:01:00Z"},
	}
	m.issueCmts = two
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/17/comments" {
			m.writeJSON(w, http.StatusOK, two)
			return true
		}
		if r.URL.Path == "/repos/acme/widget/issues/17/timeline" {
			m.writeJSON(w, http.StatusOK, []map[string]any{{"event": "closed"}})
			return true
		}
		return false
	}
	if _, err := CollectBaseline(ctx, cSmall, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrPaginationTruncated) {
		t.Fatalf("expected ErrPaginationTruncated on capped per-parent comments page, got %v", err)
	}

	// (d) Null id on non-commented event succeeds; null/missing id on commented event fails closed.
	m.issueCmts = nil
	m.issues[0].Comments = 6
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/17/timeline" {
			m.writeJSON(w, http.StatusOK, []map[string]any{{"event": "labeled", "id": nil}})
			return true
		}
		return false
	}
	if res, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); err != nil || !hasLim(res.Snapshot, "provider_comment_count_discrepancy") {
		t.Fatalf("expected null id on non-commented event to succeed, got res=%v err=%v", res, err)
	}
	m.pendingHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/widget/issues/17/timeline" {
			m.writeJSON(w, http.StatusOK, []map[string]any{{"event": "commented", "id": nil}})
			return true
		}
		return false
	}
	if _, err := CollectBaseline(ctx, c, RunOptions{RepoSlug: "acme/widget"}); !errors.Is(err, ErrPaginationTruncated) {
		t.Fatalf("expected ErrPaginationTruncated on null commented event id, got %v", err)
	}
}
