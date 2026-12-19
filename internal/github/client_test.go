package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/curedbylethe/hypomnema/internal/archive"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

func initTestRepo(t *testing.T) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	home := t.TempDir()
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1",
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	runGit("init", "-q", "-b", "main", "--template=")
	runGit("config", "user.name", "Tester")
	runGit("config", "user.email", "tester@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-q", "-m", "init")
	storeEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
	}
	return dir, storeEnv
}

func TestParseRemoteURLAndResolveSource(t *testing.T) {
	valid := map[string]string{
		"https://github.com/acme/widget.git":         "acme/widget",
		"https://github.com/acme/widget":             "acme/widget",
		"https://user:secret@github.com/acme/widget": "acme/widget",
		"ssh://git@github.com/acme/widget.git":       "acme/widget",
		"ssh://git@github.com:22/acme/widget.git":    "acme/widget",
		"git@github.com:acme/widget.git":             "acme/widget",
		"git@GitHub.com:acme/widget":                 "acme/widget",
	}
	for raw, want := range valid {
		got, err := ParseRemoteURL(raw)
		if err != nil || got != want {
			t.Errorf("ParseRemoteURL(%q) = (%q, %v), want (%q, nil)", raw, got, err, want)
		}
	}

	invalid := []string{
		"",
		"http://github.com/acme/widget.git",
		"git://github.com/acme/widget.git",
		"https://gitlab.com/acme/widget.git",
		"https://token@evil.example/acme/widget.git",
		"git@evil.example:acme/widget.git",
		"https://github.com/acme/widget/extra.git",
		"https://github.com/acme/../widget.git",
		"https://github.com/acme/widget?foo=bar",
	}
	for _, raw := range invalid {
		_, err := ParseRemoteURL(raw)
		if err == nil {
			t.Errorf("ParseRemoteURL(%q) succeeded, want error", raw)
		}
		if strings.Contains(raw, "token") && strings.Contains(err.Error(), "token") {
			t.Errorf("ParseRemoteURL(%q) leaked credential in error: %v", raw, err)
		}
	}

	ctx := context.Background()
	dir, env := initTestRepo(t)
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(append([]string(nil), env...), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	st, err := gitstore.Open(ctx, dir, gitstore.OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}

	// No origin and no manifest fails.
	if _, err := ResolveSource(ctx, st, SourceOptions{}, nil); err == nil {
		t.Fatal("expected error without origin or manifest")
	}
	// Explicit --repo works when origin is absent.
	if src, err := ResolveSource(ctx, st, SourceOptions{Repo: "acme/widget"}, nil); err != nil || src.Slug != "acme/widget" || src.SourceKind != "repo_flag" {
		t.Fatalf("expected explicit repo selection without origin, got %+v err=%v", src, err)
	}
	// Manifest fallback works when origin is absent.
	prev := &archive.Origin{Slug: "acme/widget", Aliases: []string{"acme/old-widget"}}
	src, err := ResolveSource(ctx, st, SourceOptions{}, prev)
	if err != nil || src.Slug != "acme/widget" || src.SourceKind != "manifest" {
		t.Fatalf("unexpected manifest fallback: %+v, err=%v", src, err)
	}

	runGit("remote", "add", "origin", "https://github.com/acme/widget.git")
	// Mutually exclusive flags rejected.
	if _, err := ResolveSource(ctx, st, SourceOptions{Remote: "origin", Repo: "acme/widget"}, nil); err == nil {
		t.Fatal("expected error for both --remote and --repo")
	}
	// Origin matches.
	src, err = ResolveSource(ctx, st, SourceOptions{}, nil)
	if err != nil || src.Slug != "acme/widget" || src.SourceKind != "origin" {
		t.Fatalf("unexpected origin resolution: %+v, err=%v", src, err)
	}
	// --repo mismatch blocked unless AllowSourceMismatch.
	if _, err := ResolveSource(ctx, st, SourceOptions{Repo: "other/repo"}, nil); !errors.Is(err, ErrSourceMismatch) {
		t.Fatalf("expected ErrSourceMismatch, got %v", err)
	}
	if _, err := ResolveSource(ctx, st, SourceOptions{Repo: "other/repo", AllowSourceMismatch: true}, nil); err != nil {
		t.Fatalf("expected override to succeed, got %v", err)
	}
	// Alias recorded in manifest matches origin without mismatch flag.
	if _, err := ResolveSource(ctx, st, SourceOptions{Repo: "acme/old-widget"}, prev); err != nil {
		t.Fatalf("expected alias match to succeed, got %v", err)
	}
	// Ambiguous origin fetch URLs must not be silently bypassed by --repo.
	runGit("remote", "set-url", "--add", "origin", "https://github.com/acme/other.git")
	if _, err := ResolveSource(ctx, st, SourceOptions{Repo: "acme/widget"}, nil); !errors.Is(err, ErrSourceMismatch) {
		t.Fatalf("expected ambiguous origin lookup error, got %v", err)
	}
	if src, err := ResolveSource(ctx, st, SourceOptions{Repo: "acme/widget", AllowSourceMismatch: true}, nil); err != nil || src.Slug != "acme/widget" {
		t.Fatalf("expected explicit override to allow selected repo, got %+v err=%v", src, err)
	}
}

func TestResolveTokenAndRedact(t *testing.T) {
	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("ghp_secret123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, src, err := ResolveToken(tokFile, func(string) string { return "ignored" })
	if err != nil || tok != "ghp_secret123" || src != "token_file" {
		t.Fatalf("unexpected token file result: (%q, %q, %v)", tok, src, err)
	}
	if got := RedactToken("bearer ghp_secret123 failed", tok); strings.Contains(got, tok) || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("RedactToken failed: %q", got)
	}
	emptyFile := filepath.Join(t.TempDir(), "empty")
	_ = os.WriteFile(emptyFile, []byte(" \n "), 0o600)
	if _, _, err := ResolveToken(emptyFile, nil); err == nil {
		t.Fatal("expected error for empty token file")
	}

	env := map[string]string{"GITHUB_TOKEN": "gh_env", "GH_TOKEN": "gh_cli"}
	tok, src, err = ResolveToken("", func(k string) string { return env[k] })
	if err != nil || tok != "gh_env" || src != "GITHUB_TOKEN" {
		t.Fatalf("unexpected env precedence: (%q, %q, %v)", tok, src, err)
	}
	tok, src, err = ResolveToken("", func(string) string { return "" })
	if err != nil || tok != "" || src != "anonymous" {
		t.Fatalf("expected anonymous, got (%q, %q, %v)", tok, src, err)
	}
}

func TestLinkHeaderAndScopeValidation(t *testing.T) {
	hdr := `<https://api.github.com/repositories/123/issues?state=all&after=Y3Vyc29yOnYy,foo&page=2>; rel="next", <https://api.github.com/repositories/123/issues?page=9>; rel="last"`
	links := ParseLinkHeader(hdr)
	if links["next"] != "https://api.github.com/repositories/123/issues?state=all&after=Y3Vyc29yOnYy,foo&page=2" {
		t.Fatalf("unexpected next link: %q", links["next"])
	}
	if links["last"] != "https://api.github.com/repositories/123/issues?page=9" {
		t.Fatalf("unexpected last link: %q", links["last"])
	}

	okURLs := []string{
		"https://api.github.com/repositories/42/issues/comments?page=2",
		"https://api.github.com/repos/acme/widget/pulls?page=2",
		"https://api.github.com/repos/acme/old-widget/issues/1",
	}
	for _, u := range okURLs {
		if err := ValidateScopedURL(u, "https://api.github.com", "42", "acme/widget", []string{"acme/old-widget"}); err != nil {
			t.Errorf("ValidateScopedURL(%q) failed: %v", u, err)
		}
	}
	badURLs := []string{
		"http://api.github.com/repos/acme/widget/issues",
		"https://evil.example/repos/acme/widget/issues",
		"https://api.github.com/repos/other/repo/issues",
		"https://api.github.com/repositories/99/issues",
		"https://api.github.com/repos/acme/widget/../other/issues",
		"https://api.github.com/repos/acme/widget/%2e%2e/other/issues",
		"https://user@api.github.com/repos/acme/widget/issues",
	}
	for _, u := range badURLs {
		if err := ValidateScopedURL(u, "https://api.github.com", "42", "acme/widget", nil); !errors.Is(err, ErrPaginationScope) {
			t.Errorf("ValidateScopedURL(%q) expected ErrPaginationScope, got %v", u, err)
		}
	}
}

func TestClientAuthHeadersRateLimitsAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	var sleeps []time.Duration
	var mode atomic.Int32
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Header.Get("X-GitHub-Api-Version") != PinnedAPIVersion {
			t.Errorf("missing pinned API version header, got %q", r.Header.Get("X-GitHub-Api-Version"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-GitHub-Api-Version-Selected", PinnedAPIVersion)
		w.Header().Set("Date", now.Format(http.TimeFormat))

		switch mode.Load() {
		case 1: // permission 403 must never retry
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
		case 2: // primary rate-limit 403 waits until reset and succeeds
			if n == 1 {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", now.Add(12*time.Second).Unix()))
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":1,"full_name":"acme/widget","owner":{"id":2,"login":"acme","type":"Organization"},"private":false,"visibility":"public","has_issues":true}`))
		case 3: // secondary 429 with Retry-After
			if n == 1 {
				w.Header().Set("Retry-After", "7")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"message":"secondary rate limit"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":1,"full_name":"acme/widget","owner":{"id":2,"login":"acme","type":"Organization"},"private":false,"visibility":"public","has_issues":true}`))
		case 4: // 502 retries then succeeds
			if n <= 2 {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"message":"bad gateway"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":1,"full_name":"acme/widget","owner":{"id":2,"login":"acme","type":"Organization"},"private":false,"visibility":"public","has_issues":true}`))
		case 5: // X-GitHub-SSO partial results
			w.Header().Set("X-GitHub-SSO", "required; url=https://github.com/orgs/acme/sso")
			_, _ = w.Write([]byte(`{}`))
		case 6: // mismatched selected API version
			w.Header().Set("X-GitHub-Api-Version-Selected", "2022-11-28")
			_, _ = w.Write([]byte(`{}`))
		case 7: // foreign redirect must never forward Authorization
			if r.URL.Path == "/foreign" {
				if r.Header.Get("Authorization") != "" {
					t.Error("Authorization header leaked to redirect target")
				}
				return
			}
			w.Header().Set("Location", "https://evil.example/foreign")
			w.WriteHeader(http.StatusMovedPermanently)
		case 9: // same-origin percent-encoded traversal redirect must be rejected
			w.Header().Set("Location", "/repos/acme/widget/%2e%2e/%2e%2e/user")
			w.WriteHeader(http.StatusMovedPermanently)
		case 10: // relative literal .. redirect must be rejected before ResolveReference
			w.Header().Set("Location", "/repos/acme/widget/../other/repo")
			w.WriteHeader(http.StatusMovedPermanently)
		case 8: // invalid JSON duplicate key rejected
			_, _ = w.Write([]byte(`{"id":1,"id":2}`))
		}
	}))
	defer srv.Close()

	newClient := func(sleepFn func(context.Context, time.Duration) error) *Client {
		c, err := NewClient(ClientOptions{
			BaseURL: srv.URL,
			Token:   "secret-tok",
			Now:     func() time.Time { return now },
			Sleep:   sleepFn,
		})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	recSleep := func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}

	ctx := context.Background()

	// 1. Permission 403 -> ErrForbidden, zero retries/sleeps.
	mode.Store(1)
	calls.Store(0)
	sleeps = nil
	if _, _, err := newClient(recSleep).GetRepository(ctx, "acme/widget"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
	if calls.Load() != 1 || len(sleeps) != 0 {
		t.Fatalf("permission 403 must not retry: calls=%d sleeps=%v", calls.Load(), sleeps)
	}

	// 2. Primary rate-limit 403 -> waits reset+1s and succeeds.
	mode.Store(2)
	calls.Store(0)
	sleeps = nil
	if _, _, err := newClient(recSleep).GetRepository(ctx, "acme/widget"); err != nil {
		t.Fatalf("expected primary rate-limit recovery, got %v", err)
	}
	if len(sleeps) != 1 || sleeps[0] != 13*time.Second {
		t.Fatalf("expected 13s wait, got %v", sleeps)
	}

	// 3. Secondary 429 Retry-After -> waits 7s and succeeds.
	mode.Store(3)
	calls.Store(0)
	sleeps = nil
	if _, _, err := newClient(recSleep).GetRepository(ctx, "acme/widget"); err != nil {
		t.Fatalf("expected 429 recovery, got %v", err)
	}
	if len(sleeps) != 1 || sleeps[0] != 7*time.Second {
		t.Fatalf("expected 7s wait, got %v", sleeps)
	}

	// 4. Transient 502 retries cleanly.
	mode.Store(4)
	calls.Store(0)
	sleeps = nil
	if _, _, err := newClient(recSleep).GetRepository(ctx, "acme/widget"); err != nil {
		t.Fatalf("expected 502 recovery, got %v", err)
	}
	if len(sleeps) != 2 || calls.Load() != 3 {
		t.Fatalf("expected 2 retries / 3 calls, got sleeps=%v calls=%d", sleeps, calls.Load())
	}

	// 5. X-GitHub-SSO fails closed.
	mode.Store(5)
	if _, _, err := newClient(recSleep).GetRepository(ctx, "acme/widget"); !errors.Is(err, ErrSSORequired) {
		t.Fatalf("expected ErrSSORequired, got %v", err)
	}

	// 6. Selected API version mismatch fails closed.
	mode.Store(6)
	if _, _, err := newClient(recSleep).GetRepository(ctx, "acme/widget"); err == nil || !strings.Contains(err.Error(), "2022-11-28") {
		t.Fatalf("expected API version mismatch error, got %v", err)
	}

	// 7. Foreign redirect rejected before following.
	mode.Store(7)
	if _, _, err := newClient(recSleep).GetRepository(ctx, "acme/widget"); !errors.Is(err, ErrPaginationScope) {
		t.Fatalf("expected ErrPaginationScope on foreign redirect, got %v", err)
	}

	// 9. Same-origin percent-encoded traversal redirect rejected before following.
	mode.Store(9)
	if _, _, err := newClient(recSleep).GetRepository(ctx, "acme/widget"); !errors.Is(err, ErrPaginationScope) {
		t.Fatalf("expected ErrPaginationScope on traversal redirect, got %v", err)
	}

	// 10. Relative literal .. redirect rejected before ResolveReference collapses it.
	mode.Store(10)
	if _, _, err := newClient(recSleep).GetRepository(ctx, "acme/widget"); !errors.Is(err, ErrPaginationScope) {
		t.Fatalf("expected ErrPaginationScope on relative literal .. redirect, got %v", err)
	}

	// 8. Duplicate key JSON rejected strictly.
	mode.Store(8)
	if _, _, err := newClient(recSleep).GetRepository(ctx, "acme/widget"); !errors.Is(err, archive.ErrDuplicateKey) {
		t.Fatalf("expected ErrDuplicateKey, got %v", err)
	}

	// Cancellation during rate-limit sleep stops immediately.
	mode.Store(3)
	calls.Store(0)
	cctx, cancel := context.WithCancel(ctx)
	cancelSleep := func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	if _, _, err := newClient(cancelSleep).GetRepository(cctx, "acme/widget"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestFlexibleIDAndDTOMapping(t *testing.T) {
	var id FlexibleID
	if err := id.UnmarshalJSON([]byte(`9007199254740993123`)); err != nil || id.String() != "9007199254740993123" {
		t.Fatalf("FlexibleID large integer failed: %q err=%v", id, err)
	}
	if err := id.UnmarshalJSON([]byte(`12.34`)); err == nil {
		t.Fatal("expected error for float FlexibleID")
	}

	body := "hello"
	merged := "2026-12-19T12:00:00Z"
	prDTO := PullRequestDTO{
		ID:                "1409001234567890123",
		NodeID:            "PR_1",
		Number:            42,
		HTMLURL:           "https://github.com/acme/widget/pull/42",
		Title:             "Fix bug",
		Body:              &body,
		State:             "closed",
		CreatedAt:         "2026-12-18T10:00:00+02:00",
		UpdatedAt:         "2026-12-19T12:00:00Z",
		MergedAt:          &merged,
		Base:              GitRefDTO{Ref: "main", SHA: "aaa", Label: "acme:main", Repo: &RepoRefDTO{ID: "100", FullName: "acme/widget"}},
		Head:              GitRefDTO{Ref: "fix", SHA: "bbb", Label: "fork:fix", Repo: nil},
		AuthorAssociation: "CONTRIBUTOR",
	}
	pr, err := MapPullRequest(prDTO, "8728581234567890123")
	if err != nil {
		t.Fatalf("MapPullRequest: %v", err)
	}
	if pr.CreatedAt != "2026-12-18T08:00:00Z" || pr.Head.Repo != nil || pr.Provider.IssueID != "8728581234567890123" {
		t.Fatalf("unexpected mapped PR: %+v", pr)
	}

	parent := archive.ParentRef{Kind: archive.KindPullRequest, Number: 42, ID: pr.ID}
	if _, err := MapReview(ReviewDTO{ID: "1", State: "PENDING"}, parent); err == nil {
		t.Fatal("expected PENDING review to be rejected by MapReview")
	}
	archivedAt := "2026-12-01T00:00:00Z"
	lbl := MapLabel(LabelDTO{ID: "10", Name: "old", Color: "ffffff", ArchivedAt: &archivedAt})
	if lbl.Archived == nil || !*lbl.Archived {
		t.Fatalf("expected archived=true inferred from archived_at, got %+v", lbl.Archived)
	}
}

func TestPaginationCycleAndStreamSaturation(t *testing.T) {
	type rec struct {
		ID      string `json:"id"`
		Updated string `json:"updated"`
	}
	var srv *httptest.Server
	var mode atomic.Int32
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1: // cycle in Link rel=next
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/labels?page=1>; rel="next"`, srv.URL))
			_, _ = w.Write([]byte(`[{"id":"1","updated":"2026-12-19T10:00:00Z"}]`))
		case 2: // saturated equal timestamp across 422 continuation
			since := r.URL.Query().Get("since")
			if since == "" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/issues/comments?page=2>; rel="next"`, srv.URL))
				if r.URL.Query().Get("page") == "2" {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"message":"pagination limit"}`))
					return
				}
				_, _ = w.Write([]byte(`[{"id":"1","updated":"2026-12-19T10:00:00Z"},{"id":"2","updated":"2026-12-19T10:00:00Z"}]`))
				return
			}
			// Continuation repeats same saturated bucket and hits 422 again.
			if r.URL.Query().Get("page") == "2" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"pagination limit"}`))
				return
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/issues/comments?since=%s&page=2>; rel="next"`, srv.URL, since))
			_, _ = w.Write([]byte(`[{"id":"2","updated":"2026-12-19T10:00:00Z"},{"id":"3","updated":"2026-12-19T10:00:00Z"}]`))
		case 3: // non-JSON HTML error page rejected
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html>login</html>`))
		case 4: // HTTP 422 after page 1 fails closed in paginateSimple
			if r.URL.Query().Get("page") == "2" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"pagination limit"}`))
				return
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/labels?page=2>; rel="next"`, srv.URL))
			_, _ = w.Write([]byte(`[{"id":"1","updated":"2026-12-19T10:00:00Z"}]`))
		case 5: // Empty page 1 + Link next + HTTP 422 fails closed in paginateUpdatedStream
			if r.URL.Query().Get("page") == "2" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"pagination limit"}`))
				return
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widget/issues/comments?page=2>; rel="next"`, srv.URL))
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	c, err := NewClient(ClientOptions{BaseURL: srv.URL, PerPage: 2})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	mode.Store(1)
	if _, err := paginateSimple[rec](ctx, c, "labels", srv.URL+"/repos/acme/widget/labels?page=1", "1", "acme/widget", nil); !errors.Is(err, ErrPaginationCycle) {
		t.Fatalf("expected ErrPaginationCycle, got %v", err)
	}

	mode.Store(4)
	if _, err := paginateSimple[rec](ctx, c, "labels", srv.URL+"/repos/acme/widget/labels?page=1", "1", "acme/widget", nil); !errors.Is(err, ErrPaginationTruncated) {
		t.Fatalf("expected ErrPaginationTruncated on 422 after page 1, got %v", err)
	}

	mode.Store(5)
	_, err = paginateUpdatedStream(ctx, c, StreamOptions[rec]{
		Family:         "issue_comments",
		InitialURL:     srv.URL + "/repos/acme/widget/issues/comments?sort=updated&direction=asc",
		RepoID:         "1",
		CanonicalSlug:  "acme/widget",
		BuildWindowURL: func(time.Time) string { return srv.URL + "/repos/acme/widget/issues/comments" },
		ItemID:         func(r rec) string { return r.ID },
		ItemUpdatedAt:  func(r rec) (time.Time, error) { return time.Parse(time.RFC3339, r.Updated) },
		ItemDigest:     func(r rec) (string, error) { return canonicalDigest(r) },
	})
	if !errors.Is(err, ErrPaginationTruncated) {
		t.Fatalf("expected ErrPaginationTruncated on empty page + next + 422, got %v", err)
	}

	mode.Store(2)
	_, err = paginateUpdatedStream(ctx, c, StreamOptions[rec]{
		Family:        "issue_comments",
		InitialURL:    srv.URL + "/repos/acme/widget/issues/comments?sort=updated&direction=asc",
		RepoID:        "1",
		CanonicalSlug: "acme/widget",
		BuildWindowURL: func(since time.Time) string {
			return srv.URL + "/repos/acme/widget/issues/comments?since=" + since.UTC().Format(time.RFC3339)
		},
		ProbeDescending: func(context.Context) ([]rec, error) {
			return []rec{{ID: "99", Updated: "2026-12-19T10:00:00Z"}}, nil
		},
		ItemID:        func(r rec) string { return r.ID },
		ItemUpdatedAt: func(r rec) (time.Time, error) { return time.Parse(time.RFC3339, r.Updated) },
		ItemDigest:    func(r rec) (string, error) { return canonicalDigest(r) },
	})
	if !errors.Is(err, ErrSaturatedTimestamp) {
		t.Fatalf("expected ErrSaturatedTimestamp, got %v", err)
	}

	mode.Store(3)
	if _, _, err := c.GetRepository(ctx, "acme/widget"); err == nil || !strings.Contains(err.Error(), "Content-Type") {
		t.Fatalf("expected Content-Type rejection, got %v", err)
	}
}

func TestResponseTooLargeAbortsWithoutRetry(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-GitHub-Api-Version-Selected", PinnedAPIVersion)
		_, _ = w.Write([]byte(`{"id":1,"full_name":"acme/widget","padding":"` + strings.Repeat("a", 128) + `"}`))
	}))
	defer srv.Close()

	c, err := NewClient(ClientOptions{
		BaseURL:            srv.URL,
		MaxRetries:         3,
		RetryBase:          time.Millisecond,
		MaxResponseBodyLen: 64,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = c.GetRepository(context.Background(), "acme/widget")
	if err == nil || !errors.Is(err, errResponseTooLarge) {
		t.Fatalf("expected errResponseTooLarge, got %v", err)
	}
	stats := c.Stats()
	if hits.Load() != 1 || stats.TotalRequests != 1 || stats.Retries != 0 {
		t.Fatalf("expected 1 request and 0 retries, got hits=%d stats=%+v", hits.Load(), stats)
	}
}

func TestDecodeValidatedJSONRejectsTrailingToken(t *testing.T) {
	var obj map[string]any
	if err := decodeValidatedJSON([]byte(`{"ok":true} {"extra":1}`), &obj); !errors.Is(err, archive.ErrInvalidJSON) {
		t.Fatalf("expected ErrInvalidJSON on trailing token, got %v", err)
	}
	if err := decodeValidatedJSON([]byte(`{"ok":true}`), &obj); err != nil {
		t.Fatalf("unexpected error on valid JSON: %v", err)
	}
}
