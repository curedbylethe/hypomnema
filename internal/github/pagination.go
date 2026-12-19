package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// ParseLinkHeader parses RFC 8288 Link headers into a rel -> URL map.
func ParseLinkHeader(header string) map[string]string {
	links := make(map[string]string)
	if strings.TrimSpace(header) == "" {
		return links
	}
	// Split links on commas outside angle brackets and quotes.
	var parts []string
	var start int
	inAngles := false
	inQuotes := false
	for i := 0; i < len(header); i++ {
		switch header[i] {
		case '<':
			if !inQuotes {
				inAngles = true
			}
		case '>':
			if !inQuotes {
				inAngles = false
			}
		case '"':
			if !inAngles {
				inQuotes = !inQuotes
			}
		case ',':
			if !inAngles && !inQuotes {
				parts = append(parts, header[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, header[start:])

	for _, part := range parts {
		part = strings.TrimSpace(part)
		if !strings.HasPrefix(part, "<") {
			continue
		}
		endAngle := strings.IndexByte(part, '>')
		if endAngle <= 1 {
			continue
		}
		linkURL := strings.TrimSpace(part[1:endAngle])
		params := part[endAngle+1:]
		for _, param := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(k), "rel") {
				continue
			}
			rel := strings.Trim(strings.TrimSpace(v), `"`)
			if rel != "" {
				links[strings.ToLower(rel)] = linkURL
			}
		}
	}
	return links
}

// ValidateScopedURL verifies that rawURL shares scheme/host with baseURL and targets
// the expected repository by numeric ID, canonical slug, or recorded alias.
func ValidateScopedURL(rawURL, baseURL, repoID, canonicalSlug string, aliases []string) error {
	base, err := url.Parse(baseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return fmt.Errorf("%w: invalid base URL %q", ErrPaginationScope, baseURL)
	}
	target, err := url.Parse(rawURL)
	if err != nil || target.Scheme == "" || target.Host == "" {
		return fmt.Errorf("%w: invalid link URL %q", ErrPaginationScope, rawURL)
	}
	if !strings.EqualFold(target.Scheme, base.Scheme) || !strings.EqualFold(target.Host, base.Host) {
		return fmt.Errorf("%w: link %q escaped origin %s://%s", ErrPaginationScope, rawURL, base.Scheme, base.Host)
	}
	if err := hasUnsafeURLParts(target, rawURL); err != nil {
		return err
	}
	trimmed := strings.TrimPrefix(target.Path, "/")
	if repoID != "" {
		prefix := "repositories/" + repoID
		if trimmed == prefix || strings.HasPrefix(trimmed, prefix+"/") {
			return nil
		}
	}
	checkSlug := func(slug string) bool {
		if slug == "" {
			return false
		}
		prefix := "repos/" + strings.ToLower(slug)
		low := strings.ToLower(trimmed)
		return low == prefix || strings.HasPrefix(low, prefix+"/")
	}
	if checkSlug(canonicalSlug) {
		return nil
	}
	for _, alias := range aliases {
		if checkSlug(alias) {
			return nil
		}
	}
	return fmt.Errorf("%w: link path %q outside repository %s (id=%s)", ErrPaginationScope, target.Path, canonicalSlug, repoID)
}

// SimplePageResult holds the result of following a standard Link rel="next" chain.
type SimplePageResult[T any] struct {
	Items       []T
	Pages       int
	LastPageLen int
}

// paginateSimple follows Link rel="next" verbatim with origin/scope checks and cycle detection.
// HTTP 422 after page 1 fails closed with ErrPaginationTruncated rather than silently returning partial items.
func paginateSimple[T any](
	ctx context.Context,
	c *Client,
	family string,
	initialURL string,
	repoID string,
	canonicalSlug string,
	aliases []string,
) (SimplePageResult[T], error) {
	var res SimplePageResult[T]
	visited := make(map[string]bool)
	nextURL := initialURL

	for nextURL != "" {
		if err := ValidateScopedURL(nextURL, c.baseURLStr, repoID, canonicalSlug, aliases); err != nil {
			return res, err
		}
		if visited[nextURL] {
			return res, fmt.Errorf("%w: repeated URL %s", ErrPaginationCycle, nextURL)
		}
		visited[nextURL] = true

		body, meta, err := c.getJSON(ctx, family, nextURL)
		if err != nil {
			var uErr *UnprocessableError
			if errors.As(err, &uErr) && res.Pages > 0 {
				return res, fmt.Errorf("%w: %s hit pagination limit on page %d (%s)", ErrPaginationTruncated, family, res.Pages+1, uErr.Message)
			}
			return res, err
		}
		var page []T
		if err := decodeJSONArrayPage(body, &page); err != nil {
			return res, fmt.Errorf("decode %s page %d: %w", family, res.Pages+1, err)
		}
		res.Pages++
		res.LastPageLen = len(page)
		res.Items = append(res.Items, page...)
		nextURL = strings.TrimSpace(meta.Links["next"])
	}
	return res, nil
}

// StreamOptions configures updated-ascending pagination with truncation probing and overlap windows.
type StreamOptions[T any] struct {
	Family          string
	InitialURL      string
	RepoID          string
	CanonicalSlug   string
	Aliases         []string
	BuildWindowURL  func(since time.Time) string
	ProbeDescending func(ctx context.Context) ([]T, error)
	ItemID          func(T) string
	ItemUpdatedAt   func(T) (time.Time, error)
	ItemDigest      func(T) (string, error)
	ResolveConflict func(ctx context.Context, item T) (T, bool, error)
}

// StreamResult holds deduplicated records and coverage counters from an updated-ascending stream.
type StreamResult[T any] struct {
	Items         []T
	Order         []string
	Pages         int
	Seen          int
	RecoveredGaps int
	Windows       int
	MaxUpdatedAt  time.Time
	HasMax        bool
}

const maxContinuationWindows = 500

func paginateUpdatedStream[T any](ctx context.Context, c *Client, opts StreamOptions[T]) (StreamResult[T], error) {
	seenByID := make(map[string]T)
	seenUpdated := make(map[string]time.Time)
	seenDigest := make(map[string]string)
	var order []string

	var maxUpdated time.Time
	hasMax := false
	totalPages := 0
	recoveredGaps := 0
	windowCount := 0
	hasPrevCapped := false
	var prevCappedMax time.Time
	nextWindowURL := opts.InitialURL

	recordItem := func(item T) (isNew bool, updatedAt time.Time, err error) {
		id := opts.ItemID(item)
		if err := archive.ValidateNativeID(id); err != nil {
			return false, time.Time{}, fmt.Errorf("%s invalid item id: %w", opts.Family, err)
		}
		upd, err := opts.ItemUpdatedAt(item)
		if err != nil {
			return false, time.Time{}, err
		}
		upd = upd.UTC()
		digest, err := opts.ItemDigest(item)
		if err != nil {
			return false, time.Time{}, err
		}

		prevUpd, exists := seenUpdated[id]
		if !exists {
			seenByID[id] = item
			seenUpdated[id] = upd
			seenDigest[id] = digest
			order = append(order, id)
			if !hasMax || upd.After(maxUpdated) {
				maxUpdated = upd
				hasMax = true
			}
			return true, upd, nil
		}

		if seenDigest[id] == digest {
			return false, upd, nil
		}
		if upd.After(prevUpd) {
			// Accept strictly newer live edit observed during traversal.
			seenByID[id] = item
			seenUpdated[id] = upd
			seenDigest[id] = digest
			if !hasMax || upd.After(maxUpdated) {
				maxUpdated = upd
				hasMax = true
			}
			return false, upd, nil
		}

		// Same or older timestamp with conflicting payload: attempt point resolution or fail closed.
		if opts.ResolveConflict != nil {
			resolved, ok, rErr := opts.ResolveConflict(ctx, item)
			if rErr != nil {
				return false, time.Time{}, fmt.Errorf("%w: conflict lookup for %s %s failed: %v", ErrConflictingRecord, opts.Family, id, rErr)
			}
			if ok {
				rID := opts.ItemID(resolved)
				if rID != id {
					return false, time.Time{}, fmt.Errorf("%w: conflict lookup for %s %s returned mismatched id %q", ErrConflictingRecord, opts.Family, id, rID)
				}
				rUpd, uErr := opts.ItemUpdatedAt(resolved)
				if uErr != nil {
					return false, time.Time{}, uErr
				}
				rDigest, dErr := opts.ItemDigest(resolved)
				if dErr != nil {
					return false, time.Time{}, dErr
				}
				rUpd = rUpd.UTC()
				if rUpd.After(prevUpd) || rUpd.Equal(prevUpd) {
					seenByID[id] = resolved
					seenUpdated[id] = rUpd
					seenDigest[id] = rDigest
					if !hasMax || rUpd.After(maxUpdated) {
						maxUpdated = rUpd
						hasMax = true
					}
					return false, rUpd, nil
				}
			}
		}
		return false, time.Time{}, fmt.Errorf("%w: %s item %s changed without advancing updated_at (%s)", ErrConflictingRecord, opts.Family, id, prevUpd.Format(time.RFC3339))
	}

	for {
		windowCount++
		if windowCount > maxContinuationWindows {
			return StreamResult[T]{}, fmt.Errorf("%w: %s exceeded %d continuation windows", ErrPaginationTruncated, opts.Family, maxContinuationWindows)
		}

		visited := make(map[string]bool)
		nextURL := nextWindowURL
		windowPages := 0
		windowNewIDs := 0
		windowHit422 := false
		lastPageLen := 0
		var windowMax time.Time
		hasWindowMax := false
		var prevItemUpd time.Time
		hasPrevItemUpd := false

		for nextURL != "" {
			if err := ValidateScopedURL(nextURL, c.baseURLStr, opts.RepoID, opts.CanonicalSlug, opts.Aliases); err != nil {
				return StreamResult[T]{}, err
			}
			if visited[nextURL] {
				return StreamResult[T]{}, fmt.Errorf("%w: %s repeated URL %s", ErrPaginationCycle, opts.Family, nextURL)
			}
			visited[nextURL] = true

			body, meta, err := c.getJSON(ctx, opts.Family, nextURL)
			if err != nil {
				var uErr *UnprocessableError
				if errors.As(err, &uErr) && windowPages > 0 {
					windowHit422 = true
					break
				}
				return StreamResult[T]{}, err
			}
			var page []T
			if err := decodeJSONArrayPage(body, &page); err != nil {
				return StreamResult[T]{}, fmt.Errorf("decode %s page %d: %w", opts.Family, totalPages+1, err)
			}
			windowPages++
			totalPages++
			lastPageLen = len(page)

			for _, item := range page {
				isNew, upd, rErr := recordItem(item)
				if rErr != nil {
					return StreamResult[T]{}, rErr
				}
				if hasPrevItemUpd && upd.Before(prevItemUpd) {
					return StreamResult[T]{}, fmt.Errorf("%w: %s timestamp regressed from %s to %s in ascending window", ErrPaginationTruncated, opts.Family, prevItemUpd.Format(time.RFC3339), upd.Format(time.RFC3339))
				}
				prevItemUpd = upd
				hasPrevItemUpd = true
				if isNew {
					windowNewIDs++
				}
				if !hasWindowMax || upd.After(windowMax) {
					windowMax = upd
					hasWindowMax = true
				}
			}

			nextURL = strings.TrimSpace(meta.Links["next"])
		}

		if windowCount > 1 && windowNewIDs > 0 {
			recoveredGaps += windowNewIDs
		}

		potentialCap := windowHit422 || (lastPageLen == c.perPage && nextURL == "") || windowPages >= c.capProbeThreshold
		if !potentialCap {
			// Window finished below cap; verify on continuation with no new IDs if probe disagrees.
			if windowCount > 1 && windowNewIDs == 0 && opts.ProbeDescending != nil {
				probe, pErr := opts.ProbeDescending(ctx)
				if pErr != nil {
					return StreamResult[T]{}, pErr
				}
				if truncated, err := probeShowsUnseen(probe, seenByID, maxUpdated, hasMax, opts); err != nil {
					return StreamResult[T]{}, err
				} else if truncated {
					return StreamResult[T]{}, fmt.Errorf("%w: %s continuation window returned no new records while newer items exist", ErrSaturatedTimestamp, opts.Family)
				}
			}
			break
		}

		if !hasMax || !hasWindowMax {
			if windowHit422 {
				return StreamResult[T]{}, fmt.Errorf("%w: %s hit HTTP 422 after empty page", ErrPaginationTruncated, opts.Family)
			}
			break
		}

		// When capped without HTTP 422 (e.g., terminal full page without Link next), probe newest item.
		if !windowHit422 && opts.ProbeDescending != nil {
			probe, pErr := opts.ProbeDescending(ctx)
			if pErr != nil {
				return StreamResult[T]{}, pErr
			}
			truncated, err := probeShowsUnseen(probe, seenByID, maxUpdated, hasMax, opts)
			if err != nil {
				return StreamResult[T]{}, err
			}
			if !truncated && opts.BuildWindowURL != nil {
				// Descending order is not stable across equal timestamps; verify the whole boundary bucket.
				boundaryUnseen, bErr := boundaryShowsUnseen(ctx, c, opts, seenByID, maxUpdated)
				if bErr != nil {
					return StreamResult[T]{}, bErr
				}
				truncated = boundaryUnseen
			}
			if !truncated {
				// Legitimate full final page matching newest item without unseen timestamp ties; terminate cleanly.
				break
			}
		}

		// Guard against equal-timestamp saturation: never advance +1s to escape a tie.
		if windowCount > 1 && (windowNewIDs == 0 || (hasPrevCapped && !maxUpdated.After(prevCappedMax))) {
			return StreamResult[T]{}, fmt.Errorf("%w: %s window %d stuck at %s (new=%d)", ErrSaturatedTimestamp, opts.Family, windowCount, maxUpdated.Format(time.RFC3339), windowNewIDs)
		}

		prevCappedMax = maxUpdated
		hasPrevCapped = true
		nextSince := maxUpdated.Add(-c.intraRunOverlap)
		nextWindowURL = opts.BuildWindowURL(nextSince)
		c.emit(ProgressEvent{
			Family:  opts.Family,
			Phase:   "window_continue",
			Message: fmt.Sprintf("detected potential cap at %s; continuing with overlapping since=%s", maxUpdated.Format(time.RFC3339), nextSince.Format(time.RFC3339)),
		})
	}

	items := make([]T, 0, len(order))
	for _, id := range order {
		items = append(items, seenByID[id])
	}
	return StreamResult[T]{
		Items:         items,
		Order:         order,
		Pages:         totalPages,
		Seen:          len(items),
		RecoveredGaps: recoveredGaps,
		Windows:       windowCount,
		MaxUpdatedAt:  maxUpdated,
		HasMax:        hasMax,
	}, nil
}

func decodeJSONArrayPage[T any](body []byte, dst *[]T) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return fmt.Errorf("expected JSON array page, got %q", trimmed[:min(len(trimmed), 16)])
	}
	return decodeValidatedJSON(body, dst)
}

func getArrayPage[T any](ctx context.Context, c *Client, family, rawURL string) ([]T, error) {
	body, _, err := c.getJSON(ctx, family, rawURL)
	if err != nil {
		return nil, err
	}
	var page []T
	if err := decodeJSONArrayPage(body, &page); err != nil {
		return nil, fmt.Errorf("decode %s page: %w", family, err)
	}
	return page, nil
}

func boundaryShowsUnseen[T any](ctx context.Context, c *Client, opts StreamOptions[T], seenByID map[string]T, maxUpdated time.Time) (bool, error) {
	// GitHub's since filter is exclusive, so query one representable second before the boundary and filter equality below.
	nextURL := opts.BuildWindowURL(maxUpdated.Add(-time.Second))
	visited := make(map[string]bool)
	pages := 0
	for nextURL != "" {
		if pages >= c.capProbeThreshold {
			return false, fmt.Errorf("%w: %s boundary timestamp %s requires more than %d verification pages", ErrSaturatedTimestamp, opts.Family, maxUpdated.Format(time.RFC3339), c.capProbeThreshold)
		}
		if err := ValidateScopedURL(nextURL, c.baseURLStr, opts.RepoID, opts.CanonicalSlug, opts.Aliases); err != nil {
			return false, err
		}
		if visited[nextURL] {
			return false, fmt.Errorf("%w: %s repeated URL %s", ErrPaginationCycle, opts.Family, nextURL)
		}
		visited[nextURL] = true
		body, meta, err := c.getJSON(ctx, opts.Family, nextURL)
		if err != nil {
			var uErr *UnprocessableError
			if errors.As(err, &uErr) && pages > 0 {
				return false, fmt.Errorf("%w: %s boundary timestamp %s hit pagination limit", ErrSaturatedTimestamp, opts.Family, maxUpdated.Format(time.RFC3339))
			}
			return false, err
		}
		var page []T
		if err := decodeJSONArrayPage(body, &page); err != nil {
			return false, fmt.Errorf("decode %s page: %w", opts.Family, err)
		}
		pages++
		for _, item := range page {
			upd, err := opts.ItemUpdatedAt(item)
			if err != nil {
				return false, err
			}
			if upd.UTC().Equal(maxUpdated) {
				if _, ok := seenByID[opts.ItemID(item)]; !ok {
					return true, nil
				}
			}
		}
		nextURL = strings.TrimSpace(meta.Links["next"])
		if nextURL == "" && len(page) == c.perPage {
			return false, fmt.Errorf("%w: %s boundary timestamp %s page is full without next link", ErrSaturatedTimestamp, opts.Family, maxUpdated.Format(time.RFC3339))
		}
	}
	return false, nil
}

func probeShowsUnseen[T any](probe []T, seenByID map[string]T, maxUpdated time.Time, hasMax bool, opts StreamOptions[T]) (bool, error) {
	if len(probe) == 0 {
		return false, nil
	}
	top := probe[0]
	id := opts.ItemID(top)
	upd, err := opts.ItemUpdatedAt(top)
	if err != nil {
		return false, err
	}
	upd = upd.UTC()
	if _, ok := seenByID[id]; !ok {
		return true, nil
	}
	if hasMax && upd.After(maxUpdated) {
		return true, nil
	}
	return false, nil
}

func hasUnsafeURLParts(u *url.URL, rawURL string) error {
	if u.User != nil {
		return fmt.Errorf("%w: URL %q contains unexpected userinfo", ErrPaginationScope, rawURL)
	}
	if u.Fragment != "" {
		return fmt.Errorf("%w: URL %q contains unexpected fragment", ErrPaginationScope, rawURL)
	}
	// Check both raw escaped and decoded path segments to block %2e%2e traversal.
	for _, candidate := range []string{u.EscapedPath(), u.Path} {
		for _, seg := range strings.Split(candidate, "/") {
			if seg == ".." || seg == "." {
				return fmt.Errorf("%w: URL %q contains traversal segment", ErrPaginationScope, rawURL)
			}
		}
	}
	return nil
}

func canonicalDigest(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
