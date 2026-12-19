package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

type mockGitHub struct {
	mu          sync.Mutex
	serverTime  time.Time
	repo        RepoDTO
	labels      []LabelDTO
	milestones  []MilestoneDTO
	issues      []IssueDTO
	pulls       []PullRequestDTO
	issueCmts   []IssueCommentDTO
	reviews     map[int64][]ReviewDTO
	reviewCmts  []ReviewCommentDTO
	deletedIss  map[int64]bool
	movedIss    map[int64]string
	pendingHook func(w http.ResponseWriter, r *http.Request) bool
	srv         *httptest.Server
	perPageCap  int
}

func newMockGitHub(t *testing.T, slug string) *mockGitHub {
	t.Helper()
	hasPRs := true
	m := &mockGitHub{
		serverTime: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC),
		repo: RepoDTO{
			ID:              "1503558971",
			FullName:        slug,
			Owner:           ActorDTO{ID: "106576103", Login: "acme", Type: "Organization"},
			Private:         false,
			Visibility:      "public",
			HasIssues:       true,
			HasPullRequests: &hasPRs,
		},
		reviews:    make(map[int64][]ReviewDTO),
		deletedIss: make(map[int64]bool),
		movedIss:   make(map[int64]string),
		perPageCap: 100,
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockGitHub) baseURL() string { return m.srv.URL }

func (m *mockGitHub) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-GitHub-Api-Version-Selected", PinnedAPIVersion)
	w.Header().Set("Date", m.serverTime.Format(http.TimeFormat))
	w.Header().Set("X-RateLimit-Limit", "5000")
	w.Header().Set("X-RateLimit-Remaining", "4999")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (m *mockGitHub) paginateAndWrite(w http.ResponseWriter, r *http.Request, total int, writeSlice func(start, end int)) {
	perPage := m.perPageCap
	if q := r.URL.Query().Get("per_page"); q != "" {
		if n, err := strconv.Atoi(q); err == nil && n > 0 {
			perPage = n
		}
	}
	page := 1
	if q := r.URL.Query().Get("page"); q != "" {
		if n, err := strconv.Atoi(q); err == nil && n > 0 {
			page = n
		}
	}
	start := (page - 1) * perPage
	if start > total {
		start = total
	}
	end := start + perPage
	if end > total {
		end = total
	}
	if end < total {
		nextQ := r.URL.Query()
		nextQ.Set("page", strconv.Itoa(page+1))
		nextURL := fmt.Sprintf("%s%s?%s", m.srv.URL, r.URL.Path, nextQ.Encode())
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, nextURL))
	}
	writeSlice(start, end)
}

func filterSince(ts, since string) bool {
	if since == "" {
		return true
	}
	t1, err1 := time.Parse(time.RFC3339Nano, ts)
	t2, err2 := time.Parse(time.RFC3339Nano, since)
	if err1 != nil || err2 != nil {
		return true
	}
	return !t1.Before(t2)
}

func (m *mockGitHub) handle(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.pendingHook != nil && m.pendingHook(w, r) {
		return
	}

	p := r.URL.Path
	slugPrefix := "/repos/" + m.repo.FullName
	repoIDPrefix := "/repositories/" + m.repo.ID.String()

	var rest string
	switch {
	case p == slugPrefix || strings.HasPrefix(p, slugPrefix+"/"):
		rest = strings.TrimPrefix(p, slugPrefix)
	case p == repoIDPrefix || strings.HasPrefix(p, repoIDPrefix+"/"):
		rest = strings.TrimPrefix(p, repoIDPrefix)
	default:
		// Also accept requests using the initial alias slug if renamed.
		if strings.HasPrefix(p, "/repos/") {
			parts := strings.SplitN(strings.TrimPrefix(p, "/repos/"), "/", 3)
			if len(parts) == 2 {
				rest = ""
			} else if len(parts) == 3 {
				rest = "/" + parts[2]
			}
		} else {
			m.writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
			return
		}
	}

	switch {
	case rest == "":
		m.writeJSON(w, http.StatusOK, m.repo)

	case rest == "/labels":
		labels := m.labels
		if labels == nil {
			labels = []LabelDTO{}
		}
		m.paginateAndWrite(w, r, len(labels), func(s, e int) {
			m.writeJSON(w, http.StatusOK, labels[s:e])
		})

	case rest == "/milestones":
		milestones := m.milestones
		if milestones == nil {
			milestones = []MilestoneDTO{}
		}
		m.paginateAndWrite(w, r, len(milestones), func(s, e int) {
			m.writeJSON(w, http.StatusOK, milestones[s:e])
		})

	case strings.HasPrefix(rest, "/milestones/"):
		num, _ := strconv.ParseInt(strings.TrimPrefix(rest, "/milestones/"), 10, 64)
		for _, ms := range m.milestones {
			if ms.Number == num {
				m.writeJSON(w, http.StatusOK, ms)
				return
			}
		}
		m.writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})

	case rest == "/issues":
		since := r.URL.Query().Get("since")
		dir := r.URL.Query().Get("direction")
		items := []IssueDTO{}
		for _, iss := range m.issues {
			if filterSince(iss.UpdatedAt, since) {
				items = append(items, iss)
			}
		}
		sort.Slice(items, func(i, j int) bool {
			if dir == "desc" {
				return items[i].UpdatedAt > items[j].UpdatedAt
			}
			if items[i].UpdatedAt != items[j].UpdatedAt {
				return items[i].UpdatedAt < items[j].UpdatedAt
			}
			return items[i].ID < items[j].ID
		})
		m.paginateAndWrite(w, r, len(items), func(s, e int) {
			m.writeJSON(w, http.StatusOK, items[s:e])
		})

	case rest == "/issues/comments":
		since := r.URL.Query().Get("since")
		dir := r.URL.Query().Get("direction")
		items := []IssueCommentDTO{}
		for _, c := range m.issueCmts {
			if filterSince(c.UpdatedAt, since) {
				items = append(items, c)
			}
		}
		sort.Slice(items, func(i, j int) bool {
			if dir == "desc" {
				return items[i].UpdatedAt > items[j].UpdatedAt
			}
			if items[i].UpdatedAt != items[j].UpdatedAt {
				return items[i].UpdatedAt < items[j].UpdatedAt
			}
			return items[i].ID < items[j].ID
		})
		m.paginateAndWrite(w, r, len(items), func(s, e int) {
			m.writeJSON(w, http.StatusOK, items[s:e])
		})

	case strings.HasPrefix(rest, "/issues/comments/"):
		id := strings.TrimPrefix(rest, "/issues/comments/")
		for _, c := range m.issueCmts {
			if c.ID.String() == id {
				m.writeJSON(w, http.StatusOK, c)
				return
			}
		}
		m.writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})

	case strings.HasPrefix(rest, "/issues/") && strings.HasSuffix(rest, "/comments"):
		numStr := strings.TrimSuffix(strings.TrimPrefix(rest, "/issues/"), "/comments")
		items := []IssueCommentDTO{}
		for _, c := range m.issueCmts {
			if strings.HasSuffix(c.IssueURL, "/issues/"+numStr) {
				items = append(items, c)
			}
		}
		m.paginateAndWrite(w, r, len(items), func(s, e int) {
			m.writeJSON(w, http.StatusOK, items[s:e])
		})

	case strings.HasPrefix(rest, "/issues/"):
		num, _ := strconv.ParseInt(strings.TrimPrefix(rest, "/issues/"), 10, 64)
		if loc, moved := m.movedIss[num]; moved {
			w.Header().Set("Location", loc)
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		if m.deletedIss[num] {
			m.writeJSON(w, http.StatusGone, map[string]string{"message": "This issue was deleted"})
			return
		}
		for _, iss := range m.issues {
			if iss.Number == num {
				m.writeJSON(w, http.StatusOK, iss)
				return
			}
		}
		m.writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})

	case rest == "/pulls":
		pulls := m.pulls
		if pulls == nil {
			pulls = []PullRequestDTO{}
		}
		m.paginateAndWrite(w, r, len(pulls), func(s, e int) {
			m.writeJSON(w, http.StatusOK, pulls[s:e])
		})

	case rest == "/pulls/comments":
		since := r.URL.Query().Get("since")
		dir := r.URL.Query().Get("direction")
		items := []ReviewCommentDTO{}
		for _, rc := range m.reviewCmts {
			if filterSince(rc.UpdatedAt, since) {
				items = append(items, rc)
			}
		}
		sort.Slice(items, func(i, j int) bool {
			if dir == "desc" {
				return items[i].UpdatedAt > items[j].UpdatedAt
			}
			if items[i].UpdatedAt != items[j].UpdatedAt {
				return items[i].UpdatedAt < items[j].UpdatedAt
			}
			return items[i].ID < items[j].ID
		})
		m.paginateAndWrite(w, r, len(items), func(s, e int) {
			m.writeJSON(w, http.StatusOK, items[s:e])
		})

	case strings.HasPrefix(rest, "/pulls/comments/"):
		id := strings.TrimPrefix(rest, "/pulls/comments/")
		for _, rc := range m.reviewCmts {
			if rc.ID.String() == id {
				m.writeJSON(w, http.StatusOK, rc)
				return
			}
		}
		m.writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})

	case strings.HasPrefix(rest, "/pulls/") && strings.HasSuffix(rest, "/comments"):
		numStr := strings.TrimSuffix(strings.TrimPrefix(rest, "/pulls/"), "/comments")
		items := []ReviewCommentDTO{}
		for _, rc := range m.reviewCmts {
			if strings.HasSuffix(rc.PullRequestURL, "/pulls/"+numStr) {
				items = append(items, rc)
			}
		}
		m.paginateAndWrite(w, r, len(items), func(s, e int) {
			m.writeJSON(w, http.StatusOK, items[s:e])
		})

	case strings.HasPrefix(rest, "/pulls/") && strings.Contains(rest, "/reviews/"):
		sub := strings.TrimPrefix(rest, "/pulls/")
		parts := strings.Split(sub, "/reviews/")
		num, _ := strconv.ParseInt(parts[0], 10, 64)
		id := parts[1]
		for _, rv := range m.reviews[num] {
			if rv.ID.String() == id {
				m.writeJSON(w, http.StatusOK, rv)
				return
			}
		}
		m.writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})

	case strings.HasPrefix(rest, "/pulls/") && strings.HasSuffix(rest, "/reviews"):
		num, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(rest, "/pulls/"), "/reviews"), 10, 64)
		items := m.reviews[num]
		if items == nil {
			items = []ReviewDTO{}
		}
		m.paginateAndWrite(w, r, len(items), func(s, e int) {
			m.writeJSON(w, http.StatusOK, items[s:e])
		})

	case strings.HasPrefix(rest, "/pulls/"):
		num, _ := strconv.ParseInt(strings.TrimPrefix(rest, "/pulls/"), 10, 64)
		for _, pr := range m.pulls {
			if pr.Number == num {
				m.writeJSON(w, http.StatusOK, pr)
				return
			}
		}
		m.writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})

	default:
		m.writeJSON(w, http.StatusNotFound, map[string]string{"message": "unknown path: " + p})
	}
}

func seedBasicRepo(m *mockGitHub) {
	base := m.baseURL()
	slug := m.repo.FullName
	desc := "Bug label"
	msDesc := "v1"
	body := "Initial body"
	cBody := "Initial comment"
	rBody := "Looks good"
	rcBody := "Inline nit"
	commitSHA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	mergedAt := "2026-12-18T12:00:00Z"
	revID := FlexibleID("303")
	line := int64(10)
	side := "RIGHT"

	m.labels = []LabelDTO{{ID: "311", NodeID: "LA_1", URL: base + "/repos/" + slug + "/labels/bug", Name: "bug", Description: &desc, Color: "d73a4a", Default: true}}
	m.milestones = []MilestoneDTO{{ID: "51", NodeID: "MI_1", URL: base + "/repos/" + slug + "/milestones/1", Number: 1, Title: "v1.0", Description: &msDesc, State: "open", Creator: &ActorDTO{ID: "1001", Login: "alice", Type: "User"}, CreatedAt: "2026-12-01T00:00:00Z", UpdatedAt: "2026-12-10T00:00:00Z"}}
	m.issues = []IssueDTO{
		{
			ID: "9007199254740993123", NodeID: "I_1", Number: 17, URL: base + "/repos/" + slug + "/issues/17", HTMLURL: "https://github.com/" + slug + "/issues/17",
			Title: "Bug report", Body: &body, State: "open", User: &ActorDTO{ID: "1001", Login: "alice", Type: "User"},
			Labels: m.labels, Milestone: &m.milestones[0], CreatedAt: "2026-12-10T10:00:00Z", UpdatedAt: "2026-12-18T10:00:00Z", AuthorAssociation: "MEMBER", Comments: 1,
		},
		{
			ID: "8728581234567890123", NodeID: "I_2", Number: 42, URL: base + "/repos/" + slug + "/issues/42", HTMLURL: "https://github.com/" + slug + "/pull/42",
			Title: "Fix bug", Body: &body, State: "closed", User: &ActorDTO{ID: "1002", Login: "bob", Type: "User"},
			CreatedAt: "2026-12-12T10:00:00Z", UpdatedAt: "2026-12-18T12:00:00Z", ClosedAt: &mergedAt, AuthorAssociation: "CONTRIBUTOR", Comments: 1,
			PullRequest: &PullRequestMarkerDTO{URL: base + "/repos/" + slug + "/pulls/42"},
		},
	}
	m.pulls = []PullRequestDTO{
		{
			ID: "1409001234567890123", NodeID: "PR_1", Number: 42, URL: base + "/repos/" + slug + "/pulls/42", HTMLURL: "https://github.com/" + slug + "/pull/42",
			Title: "Fix bug", Body: &body, State: "closed", Draft: false, User: &ActorDTO{ID: "1002", Login: "bob", Type: "User"},
			Labels: m.labels, Milestone: &m.milestones[0], CreatedAt: "2026-12-12T10:00:00Z", UpdatedAt: "2026-12-18T12:00:00Z",
			ClosedAt: &mergedAt, MergedAt: &mergedAt, MergeCommitSHA: &commitSHA,
			Base:              GitRefDTO{Ref: "main", SHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Label: "acme:main", Repo: &RepoRefDTO{ID: "1503558971", FullName: slug}},
			Head:              GitRefDTO{Ref: "fix", SHA: "cccccccccccccccccccccccccccccccccccccccc", Label: "fork:fix", Repo: nil},
			AuthorAssociation: "CONTRIBUTOR",
		},
	}
	m.issueCmts = []IssueCommentDTO{
		{ID: "201", URL: base + "/repos/" + slug + "/issues/comments/201", HTMLURL: "https://github.com/" + slug + "/issues/17#issuecomment-201", IssueURL: base + "/repos/" + slug + "/issues/17", User: &ActorDTO{ID: "1001", Login: "alice", Type: "User"}, Body: &cBody, CreatedAt: "2026-12-18T10:05:00Z", UpdatedAt: "2026-12-18T10:05:00Z"},
		{ID: "202", URL: base + "/repos/" + slug + "/issues/comments/202", HTMLURL: "https://github.com/" + slug + "/pull/42#issuecomment-202", IssueURL: base + "/repos/" + slug + "/issues/42", User: &ActorDTO{ID: "1001", Login: "alice", Type: "User"}, Body: &cBody, CreatedAt: "2026-12-18T11:00:00Z", UpdatedAt: "2026-12-18T11:00:00Z"},
	}
	m.reviews[42] = []ReviewDTO{
		{ID: "303", URL: base + "/repos/" + slug + "/pulls/42/reviews/303", HTMLURL: "https://github.com/" + slug + "/pull/42#pullrequestreview-303", PullRequestURL: base + "/repos/" + slug + "/pulls/42", User: &ActorDTO{ID: "1003", Login: "carol", Type: "User"}, Body: &rBody, State: "APPROVED", CommitID: &commitSHA, SubmittedAt: &mergedAt},
	}
	m.reviewCmts = []ReviewCommentDTO{
		{ID: "404", URL: base + "/repos/" + slug + "/pulls/comments/404", HTMLURL: "https://github.com/" + slug + "/pull/42#discussion_r404", PullRequestURL: base + "/repos/" + slug + "/pulls/42", PullRequestReviewID: &revID, User: &ActorDTO{ID: "1003", Login: "carol", Type: "User"}, Body: &rcBody, Path: "main.go", DiffHunk: "@@ -1 +1 @@\n+x", CommitID: &commitSHA, OriginalCommitID: &commitSHA, Line: &line, OriginalLine: &line, Side: &side, CreatedAt: "2026-12-18T11:30:00Z", UpdatedAt: "2026-12-18T11:30:00Z"},
	}
}

func TestBaselineQuietDeltaAffectedSyncAndFullReconcile(t *testing.T) {
	ctx := context.Background()
	m := newMockGitHub(t, "acme/widget")
	seedBasicRepo(m)

	dir, env := initTestRepo(t)
	st, err := gitstore.Open(ctx, dir, gitstore.OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}

	newClient := func() *Client {
		c, err := NewClient(ClientOptions{
			BaseURL: m.baseURL(),
			Token:   "tok-test",
			Now:     func() time.Time { return m.serverTime },
		})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	// 1. Baseline archive.
	baseRes, err := CollectBaseline(ctx, newClient(), RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("CollectBaseline: %v", err)
	}
	if len(baseRes.Snapshot.Issues) != 1 || len(baseRes.Snapshot.PullRequests) != 1 || len(baseRes.Snapshot.IssueComments) != 2 || len(baseRes.Snapshot.Reviews) != 1 || len(baseRes.Snapshot.ReviewComments) != 1 {
		t.Fatalf("unexpected baseline counts: iss=%d pr=%d ic=%d rev=%d rc=%d",
			len(baseRes.Snapshot.Issues), len(baseRes.Snapshot.PullRequests), len(baseRes.Snapshot.IssueComments), len(baseRes.Snapshot.Reviews), len(baseRes.Snapshot.ReviewComments))
	}
	if baseRes.Snapshot.PullRequests[0].Provider.IssueID != "8728581234567890123" {
		t.Fatalf("PR provider.issue_id lost precision: %q", baseRes.Snapshot.PullRequests[0].Provider.IssueID)
	}
	empty := ""
	pub1, err := st.Publish(ctx, baseRes.Snapshot, gitstore.PublishOptions{AcknowledgeDisclosure: true, ExpectedParentOID: &empty})
	if err != nil {
		t.Fatalf("Publish baseline: %v", err)
	}
	if _, err := st.Verify(ctx, ""); err != nil {
		t.Fatalf("Verify baseline: %v", err)
	}

	// 2. Quiet incremental sync (~7 requests).
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	_, oid1, loaded1, err := st.LoadSnapshot(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	quietRes, err := Sync(ctx, newClient(), loaded1, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("quiet Sync: %v", err)
	}
	if quietRes.Stats.TotalRequests != 7 {
		t.Fatalf("expected 7 requests for quiet delta, got %d (%+v)", quietRes.Stats.TotalRequests, quietRes.Stats.ByFamily)
	}
	if quietRes.Snapshot.Manifest.Coverage["reviews"].Mode != "affected_parents" {
		t.Fatalf("expected reviews mode affected_parents, got %s", quietRes.Snapshot.Manifest.Coverage["reviews"].Mode)
	}
	pub2, err := st.Publish(ctx, quietRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid1})
	if err != nil {
		t.Fatalf("Publish quiet sync: %v", err)
	}
	if pub2.TipOID == pub1.TipOID {
		t.Fatal("expected manifest checkpoint update commit")
	}

	// 3. New PR comment arrives -> incremental sync refreshes PR #42 and its reviews.
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	newBody := "Follow-up on PR 42"
	m.issueCmts = append(m.issueCmts, IssueCommentDTO{
		ID: "203", URL: m.baseURL() + "/repos/acme/widget/issues/comments/203", HTMLURL: "https://github.com/acme/widget/pull/42#issuecomment-203",
		IssueURL: m.baseURL() + "/repos/acme/widget/issues/42", User: &ActorDTO{ID: "1002", Login: "bob", Type: "User"},
		Body: &newBody, CreatedAt: m.serverTime.Format(time.RFC3339), UpdatedAt: m.serverTime.Format(time.RFC3339),
	})
	_, oid2, loaded2, err := st.LoadSnapshot(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	incRes, err := Sync(ctx, newClient(), loaded2, RunOptions{RepoSlug: "acme/widget"})
	if err != nil {
		t.Fatalf("incremental Sync: %v", err)
	}
	if len(incRes.Snapshot.IssueComments) != 3 || len(incRes.AffectedPRs) != 1 || incRes.AffectedPRs[0] != 42 {
		t.Fatalf("unexpected incremental sync result: ic=%d affected=%v", len(incRes.Snapshot.IssueComments), incRes.AffectedPRs)
	}
	if _, err := st.Publish(ctx, incRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid2}); err != nil {
		t.Fatalf("Publish incremental sync: %v", err)
	}

	// 4. Full reconciliation after issue #17 vanishes with 410 retains prior record as unconfirmed.
	m.serverTime = m.serverTime.Add(10 * time.Minute)
	m.issues = m.issues[1:] // remove issue #17 from list
	m.deletedIss[17] = true
	_, oid3, loaded3, err := st.LoadSnapshot(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	fullRes, err := Sync(ctx, newClient(), loaded3, RunOptions{RepoSlug: "acme/widget", Full: true})
	if err != nil {
		t.Fatalf("full Sync: %v", err)
	}
	if len(fullRes.Snapshot.Issues) != 1 {
		t.Fatalf("expected issue #17 retained, got %d issues", len(fullRes.Snapshot.Issues))
	}
	if len(fullRes.Snapshot.Manifest.Unconfirmed) == 0 || fullRes.Snapshot.Manifest.Unconfirmed[0].Reason != "provider_deleted_410" {
		t.Fatalf("expected provider_deleted_410 unconfirmed entry, got %+v", fullRes.Snapshot.Manifest.Unconfirmed)
	}
	if _, err := st.Publish(ctx, fullRes.Snapshot, gitstore.PublishOptions{ExpectedParentOID: &oid3}); err != nil {
		t.Fatalf("Publish full sync: %v", err)
	}
	if _, err := st.Verify(ctx, ""); err != nil {
		t.Fatalf("Verify after full sync: %v", err)
	}
}
