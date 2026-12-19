package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// Sentinel errors returned by the GitHub collector and sync engine.
var (
	ErrAuthFailed          = errors.New("github authentication failed (401)")
	ErrForbidden           = errors.New("github access denied (403)")
	ErrSSORequired         = errors.New("github SAML SSO authorization required")
	ErrNotFound            = errors.New("github resource not found (404)")
	ErrGone                = errors.New("github resource gone (410)")
	ErrRedirect            = errors.New("github redirect response")
	ErrUnprocessableEntity = errors.New("github unprocessable entity (422)")
	ErrRateLimitExhausted  = errors.New("github rate-limit budget exhausted")
	ErrClockAnomaly        = errors.New("github server clock anomaly")
	ErrAccessDowngraded    = errors.New("github access class downgraded from authenticated to anonymous")
	ErrSourceMismatch      = errors.New("github source repository does not match local origin")
	ErrPaginationCycle     = errors.New("github pagination cycle detected")
	ErrPaginationScope     = errors.New("github pagination link escaped repository scope")
	ErrPaginationTruncated = errors.New("github pagination appears truncated")
	ErrSaturatedTimestamp  = errors.New("github updated_at bucket saturated with no safe advance")
	ErrConflictingRecord   = errors.New("github returned conflicting versions for the same record id")
	ErrFeatureDisabled     = errors.New("github repository feature disabled while previously archived records vanished")
	ErrFeatureFlagsChanged = errors.New("github repository feature flags changed mid-run")
)

const (
	defaultAcceptJSON         = "application/vnd.github+json"
	defaultMaxRetries         = 3
	defaultMaxRateLimitWaits  = 5
	defaultMaxRateLimitWait   = 65 * time.Minute
	defaultSecondaryWaitBase  = 60 * time.Second
	defaultRetryBase          = 500 * time.Millisecond
	defaultPerPage            = 100
	defaultCapProbeThreshold  = 300
	defaultIntraRunOverlap    = 5 * time.Second
	defaultMaxResponseBodyLen = 64 << 20 // 64 MiB defensive cap per page/response
)

// RedirectError represents an unfollowed HTTP 3xx redirect returned by GitHub.
type RedirectError struct {
	StatusCode int
	Location   string
}

func (e *RedirectError) Error() string {
	return fmt.Sprintf("%s: HTTP %d -> %s", ErrRedirect.Error(), e.StatusCode, e.Location)
}

func (e *RedirectError) Unwrap() error { return ErrRedirect }

// UnprocessableError represents an HTTP 422 response (often pagination cap).
type UnprocessableError struct {
	Message string
}

func (e *UnprocessableError) Error() string {
	if e.Message == "" {
		return ErrUnprocessableEntity.Error()
	}
	return fmt.Sprintf("%s: %s", ErrUnprocessableEntity.Error(), e.Message)
}

func (e *UnprocessableError) Unwrap() error { return ErrUnprocessableEntity }

// ProgressEvent reports collection or rate-limit progress without exposing credentials.
type ProgressEvent struct {
	Family   string
	Phase    string
	Message  string
	Current  int
	Total    int
	WaitTime time.Duration
}

// RequestStats summarizes API usage for a client instance.
type RequestStats struct {
	TotalRequests          int            `json:"total_requests"`
	ByFamily               map[string]int `json:"by_family"`
	Retries                int            `json:"retries"`
	RateLimitWaits         int            `json:"rate_limit_waits"`
	LastRateLimitLimit     *int           `json:"last_rate_limit_limit,omitempty"`
	LastRateLimitRemaining *int           `json:"last_rate_limit_remaining,omitempty"`
	LastRateLimitReset     *int64         `json:"last_rate_limit_reset,omitempty"`
	SelectedAPIVersion     string         `json:"selected_api_version,omitempty"`
}

// ClientOptions configures a GitHub REST API client.
type ClientOptions struct {
	BaseURL                  string
	Token                    string
	UserAgent                string
	HTTPClient               *http.Client
	Now                      func() time.Time
	Sleep                    func(context.Context, time.Duration) error
	Progress                 func(ProgressEvent)
	MaxRetries               int
	MaxRateLimitWaits        int
	MaxRateLimitWaitDuration time.Duration
	RetryBase                time.Duration
	SecondaryWaitBase        time.Duration
	PerPage                  int
	CapProbeThreshold        int
	IntraRunOverlap          time.Duration
	MaxResponseBodyLen       int64
}

// ResponseMeta captures validated response headers for a successful API call.
type ResponseMeta struct {
	StatusCode int
	ServerTime time.Time
	HasTime    bool
	Links      map[string]string
	Header     http.Header
}

// Client executes pinned, read-only GitHub.com REST requests.
type Client struct {
	baseURL                  *url.URL
	baseURLStr               string
	token                    string
	userAgent                string
	httpClient               *http.Client
	now                      func() time.Time
	sleep                    func(context.Context, time.Duration) error
	progress                 func(ProgressEvent)
	maxRetries               int
	maxRateLimitWaits        int
	maxRateLimitWaitDuration time.Duration
	retryBase                time.Duration
	secondaryWaitBase        time.Duration
	perPage                  int
	capProbeThreshold        int
	intraRunOverlap          time.Duration
	maxResponseBodyLen       int64

	mu    sync.Mutex
	stats RequestStats
}

// NewClient validates BaseURL and constructs a Client that never auto-follows redirects.
func NewClient(opts ClientOptions) (*Client, error) {
	rawBase := opts.BaseURL
	if rawBase == "" {
		rawBase = DefaultAPIBaseURL
	}
	rawBase = strings.TrimRight(rawBase, "/")
	u, err := url.Parse(rawBase)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid GitHub API base URL %q", rawBase)
	}
	if strings.EqualFold(u.Hostname(), "api.github.com") && !strings.EqualFold(u.Scheme, "https") {
		return nil, fmt.Errorf("HTTPS is required for %s", u.Host)
	}
	if strings.ContainsAny(opts.Token, "\r\n") {
		return nil, fmt.Errorf("token contains invalid newline characters")
	}

	var hc http.Client
	if opts.HTTPClient != nil {
		hc = *opts.HTTPClient
	} else {
		hc.Timeout = 60 * time.Second
	}
	// Never auto-follow redirects so Authorization headers cannot leak to other hosts.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := opts.Sleep
	if sleepFn == nil {
		sleepFn = contextSleep
	}
	ua := opts.UserAgent
	if ua == "" {
		ua = "hypomnema/0.1.0-dev"
	}
	maxRetries := opts.MaxRetries
	if maxRetries <= 0 {
		maxRetries = defaultMaxRetries
	}
	maxRateWaits := opts.MaxRateLimitWaits
	if maxRateWaits <= 0 {
		maxRateWaits = defaultMaxRateLimitWaits
	}
	maxRateWaitDur := opts.MaxRateLimitWaitDuration
	if maxRateWaitDur <= 0 {
		maxRateWaitDur = defaultMaxRateLimitWait
	}
	retryBase := opts.RetryBase
	if retryBase <= 0 {
		retryBase = defaultRetryBase
	}
	secBase := opts.SecondaryWaitBase
	if secBase <= 0 {
		secBase = defaultSecondaryWaitBase
	}
	perPage := opts.PerPage
	if perPage <= 0 {
		perPage = defaultPerPage
	}
	capThresh := opts.CapProbeThreshold
	if capThresh <= 0 {
		capThresh = defaultCapProbeThreshold
	}
	overlap := opts.IntraRunOverlap
	if overlap <= 0 {
		overlap = defaultIntraRunOverlap
	}
	maxBodyLen := opts.MaxResponseBodyLen
	if maxBodyLen <= 0 {
		maxBodyLen = defaultMaxResponseBodyLen
	}

	return &Client{
		baseURL:                  u,
		baseURLStr:               rawBase,
		token:                    opts.Token,
		userAgent:                ua,
		httpClient:               &hc,
		now:                      nowFn,
		sleep:                    sleepFn,
		progress:                 opts.Progress,
		maxRetries:               maxRetries,
		maxRateLimitWaits:        maxRateWaits,
		maxRateLimitWaitDuration: maxRateWaitDur,
		retryBase:                retryBase,
		secondaryWaitBase:        secBase,
		perPage:                  perPage,
		capProbeThreshold:        capThresh,
		intraRunOverlap:          overlap,
		maxResponseBodyLen:       maxBodyLen,
		stats: RequestStats{
			ByFamily: make(map[string]int),
		},
	}, nil
}

// BaseURL returns the normalized base URL of this client.
func (c *Client) BaseURL() string { return c.baseURLStr }

// Authenticated reports whether the client carries a read-only token.
func (c *Client) Authenticated() bool { return c.token != "" }

// AccessClass returns "authenticated" or "anonymous".
func (c *Client) AccessClass() string {
	if c.token != "" {
		return "authenticated"
	}
	return "anonymous"
}

// Stats returns a snapshot copy of recorded API request metrics.
func (c *Client) Stats() RequestStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.stats
	out.ByFamily = make(map[string]int, len(c.stats.ByFamily))
	for k, v := range c.stats.ByFamily {
		out.ByFamily[k] = v
	}
	if c.stats.LastRateLimitLimit != nil {
		v := *c.stats.LastRateLimitLimit
		out.LastRateLimitLimit = &v
	}
	if c.stats.LastRateLimitRemaining != nil {
		v := *c.stats.LastRateLimitRemaining
		out.LastRateLimitRemaining = &v
	}
	if c.stats.LastRateLimitReset != nil {
		v := *c.stats.LastRateLimitReset
		out.LastRateLimitReset = &v
	}
	return out
}

func (c *Client) emit(ev ProgressEvent) {
	if c.progress != nil {
		ev.Message = RedactToken(ev.Message, c.token)
		c.progress(ev)
	}
}

func (c *Client) redactErr(err error) error {
	if err == nil || c.token == "" {
		return err
	}
	msg := err.Error()
	redacted := RedactToken(msg, c.token)
	if redacted == msg {
		return err
	}
	return errors.New(redacted)
}

func (c *Client) matchesBaseOrigin(u *url.URL) bool {
	return strings.EqualFold(u.Scheme, c.baseURL.Scheme) && strings.EqualFold(u.Host, c.baseURL.Host)
}

func (c *Client) recordRequest(family string, h http.Header) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.TotalRequests++
	c.stats.ByFamily[family]++
	if h == nil {
		return
	}
	if v := strings.TrimSpace(h.Get("X-GitHub-Api-Version-Selected")); v != "" {
		c.stats.SelectedAPIVersion = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(h.Get("X-RateLimit-Limit"))); err == nil {
		c.stats.LastRateLimitLimit = &v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(h.Get("X-RateLimit-Remaining"))); err == nil {
		c.stats.LastRateLimitRemaining = &v
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-RateLimit-Reset")), 10, 64); err == nil {
		c.stats.LastRateLimitReset = &v
	}
}

func (c *Client) recordRetry() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.Retries++
}

func (c *Client) recordRateLimitWait() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.RateLimitWaits++
}

func (c *Client) getJSON(ctx context.Context, family, rawURL string) ([]byte, ResponseMeta, error) {
	target, err := url.Parse(rawURL)
	if err != nil || target.Scheme == "" || target.Host == "" {
		return nil, ResponseMeta{}, fmt.Errorf("invalid request URL %q", RedactToken(rawURL, c.token))
	}
	if !c.matchesBaseOrigin(target) {
		return nil, ResponseMeta{}, fmt.Errorf("%w: refusing request to foreign origin %s://%s", ErrPaginationScope, target.Scheme, target.Host)
	}

	retryAttempts := 0
	rateWaits := 0

	for {
		if err := ctx.Err(); err != nil {
			return nil, ResponseMeta{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, ResponseMeta{}, c.redactErr(err)
		}
		req.Header.Set("Accept", defaultAcceptJSON)
		req.Header.Set("X-GitHub-Api-Version", PinnedAPIVersion)
		req.Header.Set("User-Agent", c.userAgent)
		if c.token != "" && c.matchesBaseOrigin(req.URL) {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			c.recordRequest(family, nil)
			if ctx.Err() != nil {
				return nil, ResponseMeta{}, ctx.Err()
			}
			if retryAttempts >= c.maxRetries {
				return nil, ResponseMeta{}, fmt.Errorf("request %s failed after %d retries: %s", family, retryAttempts, RedactToken(err.Error(), c.token))
			}
			delay := c.retryBase << retryAttempts
			retryAttempts++
			c.recordRetry()
			c.emit(ProgressEvent{Family: family, Phase: "retry", Message: "transient transport error; backing off", WaitTime: delay})
			if sleepErr := c.sleep(ctx, delay); sleepErr != nil {
				return nil, ResponseMeta{}, sleepErr
			}
			continue
		}

		c.recordRequest(family, resp.Header)
		meta := ResponseMeta{
			StatusCode: resp.StatusCode,
			Links:      ParseLinkHeader(resp.Header.Get("Link")),
			Header:     resp.Header.Clone(),
		}
		if dateHdr := strings.TrimSpace(resp.Header.Get("Date")); dateHdr != "" {
			if t, parseErr := http.ParseTime(dateHdr); parseErr == nil {
				meta.ServerTime = t.UTC()
				meta.HasTime = true
			}
		}

		if sel := strings.TrimSpace(resp.Header.Get("X-GitHub-Api-Version-Selected")); sel != "" && sel != PinnedAPIVersion {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			return nil, meta, fmt.Errorf("unexpected X-GitHub-Api-Version-Selected %q (expected %q)", sel, PinnedAPIVersion)
		}
		if sso := strings.TrimSpace(resp.Header.Get("X-GitHub-SSO")); sso != "" {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			return nil, meta, fmt.Errorf("%w: partial results signaled by X-GitHub-SSO", ErrSSORequired)
		}

		// Handle unfollowed redirects explicitly.
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			loc := resp.Header.Get("Location")
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			return nil, meta, &RedirectError{StatusCode: resp.StatusCode, Location: RedactToken(loc, c.token)}
		}

		body, readErr := readBoundedBody(resp.Body, c.maxResponseBodyLen)
		_ = resp.Body.Close()
		if readErr != nil {
			if ctx.Err() != nil {
				return nil, meta, ctx.Err()
			}
			if errors.Is(readErr, errResponseTooLarge) {
				return nil, meta, fmt.Errorf("read %s response failed: %w", family, readErr)
			}
			if retryAttempts >= c.maxRetries {
				return nil, meta, fmt.Errorf("read %s response failed: %s", family, RedactToken(readErr.Error(), c.token))
			}
			delay := c.retryBase << retryAttempts
			retryAttempts++
			c.recordRetry()
			if sleepErr := c.sleep(ctx, delay); sleepErr != nil {
				return nil, meta, sleepErr
			}
			continue
		}
		if resp.ContentLength >= 0 && int64(len(body)) != resp.ContentLength {
			return nil, meta, fmt.Errorf("truncated HTTP response for %s: got %d bytes, expected %d", family, len(body), resp.ContentLength)
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			ct := strings.ToLower(resp.Header.Get("Content-Type"))
			if !strings.Contains(ct, "json") {
				return nil, meta, fmt.Errorf("unexpected Content-Type %q for %s (expected JSON)", resp.Header.Get("Content-Type"), family)
			}
			if err := archive.ValidateJSONStrict(body); err != nil {
				return nil, meta, fmt.Errorf("invalid JSON response for %s: %w", family, err)
			}
			return body, meta, nil
		}

		apiMsg := extractAPIErrorMessage(body)
		apiMsg = RedactToken(apiMsg, c.token)

		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return nil, meta, fmt.Errorf("%w: %s", ErrAuthFailed, apiMsg)
		case http.StatusNotFound:
			return nil, meta, fmt.Errorf("%w: %s", ErrNotFound, apiMsg)
		case http.StatusGone:
			return nil, meta, fmt.Errorf("%w: %s", ErrGone, apiMsg)
		case http.StatusUnprocessableEntity:
			return nil, meta, &UnprocessableError{Message: apiMsg}
		case http.StatusForbidden, http.StatusTooManyRequests:
			if resp.StatusCode == http.StatusForbidden && !isRateLimitedResponse(resp.Header, apiMsg) {
				return nil, meta, fmt.Errorf("%w: %s", ErrForbidden, apiMsg)
			}
			if rateWaits >= c.maxRateLimitWaits {
				return nil, meta, fmt.Errorf("%w: exceeded %d rate-limit waits (%s)", ErrRateLimitExhausted, c.maxRateLimitWaits, apiMsg)
			}
			wait := c.computeRateLimitWait(resp.Header, rateWaits)
			if wait > c.maxRateLimitWaitDuration {
				return nil, meta, fmt.Errorf("%w: required wait %s exceeds max %s", ErrRateLimitExhausted, wait, c.maxRateLimitWaitDuration)
			}
			rateWaits++
			c.recordRateLimitWait()
			c.emit(ProgressEvent{
				Family:   family,
				Phase:    "rate_limit",
				Message:  fmt.Sprintf("HTTP %d rate limit; waiting %s", resp.StatusCode, wait.Round(time.Second)),
				WaitTime: wait,
			})
			if sleepErr := c.sleep(ctx, wait); sleepErr != nil {
				return nil, meta, sleepErr
			}
			continue
		default:
			if resp.StatusCode >= 500 && resp.StatusCode <= 599 {
				if retryAttempts >= c.maxRetries {
					return nil, meta, fmt.Errorf("github HTTP %d for %s after %d retries: %s", resp.StatusCode, family, retryAttempts, apiMsg)
				}
				delay := c.retryBase << retryAttempts
				retryAttempts++
				c.recordRetry()
				c.emit(ProgressEvent{Family: family, Phase: "retry", Message: fmt.Sprintf("HTTP %d; backing off", resp.StatusCode), WaitTime: delay})
				if sleepErr := c.sleep(ctx, delay); sleepErr != nil {
					return nil, meta, sleepErr
				}
				continue
			}
			return nil, meta, fmt.Errorf("github HTTP %d for %s: %s", resp.StatusCode, family, apiMsg)
		}
	}
}

var errResponseTooLarge = errors.New("response body exceeded size limit")

func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w (%d bytes)", errResponseTooLarge, limit)
	}
	return data, nil
}

func extractAPIErrorMessage(body []byte) string {
	var payload struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err == nil && strings.TrimSpace(payload.Message) != "" {
		return strings.TrimSpace(payload.Message)
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 240 {
		return s[:240]
	}
	return s
}

func isRateLimitedResponse(h http.Header, msg string) bool {
	if strings.TrimSpace(h.Get("X-RateLimit-Remaining")) == "0" {
		return true
	}
	if strings.TrimSpace(h.Get("Retry-After")) != "" {
		return true
	}
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "rate limit") || strings.Contains(lower, "abuse detection")
}

func (c *Client) computeRateLimitWait(h http.Header, attempt int) time.Duration {
	now := c.now().UTC()
	if ra := strings.TrimSpace(h.Get("Retry-After")); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil {
			if secs < 1 {
				secs = 1
			}
			return time.Duration(secs) * time.Second
		}
		if t, err := http.ParseTime(ra); err == nil {
			d := t.UTC().Sub(now)
			if d < time.Second {
				d = time.Second
			}
			return d
		}
	}
	if strings.TrimSpace(h.Get("X-RateLimit-Remaining")) == "0" {
		if resetRaw := strings.TrimSpace(h.Get("X-RateLimit-Reset")); resetRaw != "" {
			if unix, err := strconv.ParseInt(resetRaw, 10, 64); err == nil {
				d := time.Unix(unix, 0).UTC().Sub(now) + time.Second
				if d < time.Second {
					d = time.Second
				}
				return d
			}
		}
	}
	// Secondary rate limit exponential backoff with bounded deterministic wait.
	wait := c.secondaryWaitBase << attempt
	if wait > c.maxRateLimitWaitDuration {
		wait = c.maxRateLimitWaitDuration
	}
	return wait
}

func contextSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) repoURL(slug, suffix string) string {
	return c.baseURLStr + "/repos/" + slug + suffix
}

func (c *Client) validateRepoRedirect(loc string) (string, error) {
	u, err := url.Parse(loc)
	if err != nil {
		return "", fmt.Errorf("invalid redirect location %q", loc)
	}
	if err := hasUnsafeURLParts(u, loc); err != nil {
		return "", err
	}
	if !u.IsAbs() {
		u = c.baseURL.ResolveReference(u)
	}
	if !c.matchesBaseOrigin(u) {
		return "", fmt.Errorf("%w: repository redirect escaped origin to %s://%s", ErrPaginationScope, u.Scheme, u.Host)
	}
	if err := hasUnsafeURLParts(u, loc); err != nil {
		return "", err
	}
	if !strings.HasPrefix(u.Path, "/repos/") && !strings.HasPrefix(u.Path, "/repositories/") {
		return "", fmt.Errorf("%w: repository redirect escaped /repos scope: %s", ErrPaginationScope, u.Path)
	}
	return u.String(), nil
}

// GetRepository resolves repository metadata, following up to 3 validated same-origin repo redirects.
func (c *Client) GetRepository(ctx context.Context, slug string) (RepoDTO, ResponseMeta, error) {
	nextURL := c.repoURL(slug, "")
	for hop := 0; hop < 4; hop++ {
		body, meta, err := c.getJSON(ctx, "repo", nextURL)
		if err != nil {
			var redir *RedirectError
			if errors.As(err, &redir) && hop < 3 {
				resolved, rErr := c.validateRepoRedirect(redir.Location)
				if rErr != nil {
					return RepoDTO{}, meta, rErr
				}
				nextURL = resolved
				continue
			}
			return RepoDTO{}, meta, err
		}
		var repo RepoDTO
		if err := decodeValidatedJSON(body, &repo); err != nil {
			return RepoDTO{}, meta, fmt.Errorf("decode repository metadata: %w", err)
		}
		return repo, meta, nil
	}
	return RepoDTO{}, ResponseMeta{}, fmt.Errorf("%w: too many repository redirects", ErrRedirect)
}

// decodeValidatedJSON decodes bytes already verified by archive.ValidateJSONStrict in Client.getJSON.
func decodeValidatedJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %v", archive.ErrInvalidJSON, err)
	}
	if tok, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("%w: trailing token %v", archive.ErrInvalidJSON, tok)
	}
	return nil
}

func (c *Client) getSingleDTO(ctx context.Context, family, rawURL string, dst any) (ResponseMeta, error) {
	body, meta, err := c.getJSON(ctx, family, rawURL)
	if err != nil {
		return meta, err
	}
	if err := decodeValidatedJSON(body, dst); err != nil {
		return meta, fmt.Errorf("decode %s: %w", family, err)
	}
	return meta, nil
}
