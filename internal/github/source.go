package github

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/curedbylethe/hypomnema/internal/archive"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

const (
	// ProviderName identifies GitHub in canonical archive manifests.
	ProviderName = "github"
	// DefaultInstance is the canonical lowercase hostname for GitHub.com.
	DefaultInstance = "github.com"
	// DefaultAPIBaseURL is the production GitHub.com REST API origin.
	DefaultAPIBaseURL = "https://api.github.com"
	// PinnedAPIVersion is the GitHub REST API version required for all calls.
	PinnedAPIVersion = "2026-03-10"
)

var (
	slugPartRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	scpRemoteRe = regexp.MustCompile(`^([^/@:\s]+)@([^/:\s]+):(.+)$`)
	urlCredRe   = regexp.MustCompile(`^(https?|ssh|git)://[^/@\s]+@`)
)

// SourceOptions selects the GitHub source repository for archive or sync.
type SourceOptions struct {
	Remote              string
	Repo                string
	AllowSourceMismatch bool
}

// ResolvedSource describes the validated GitHub slug and how it was selected.
type ResolvedSource struct {
	Slug       string
	SourceKind string // "repo_flag", "remote", "origin", "manifest"
}

// ValidateSlug checks owner/repo syntax and rejects whitespace, traversal, and extra segments.
func ValidateSlug(slug string) (owner, repo string, err error) {
	if slug == "" || strings.TrimSpace(slug) != slug {
		return "", "", fmt.Errorf("invalid GitHub repository slug %q", slug)
	}
	parts := strings.Split(slug, "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("invalid GitHub repository slug %q: expected owner/repo", slug)
	}
	owner, repo = parts[0], parts[1]
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || !slugPartRe.MatchString(p) {
			return "", "", fmt.Errorf("invalid GitHub repository slug %q: invalid segment %q", slug, p)
		}
	}
	return owner, repo, nil
}

// ParseRemoteURL parses supported GitHub.com remote URLs (HTTPS, SSH URL, SCP) into owner/repo.
// Credentials in raw URLs are always redacted from returned errors.
func ParseRemoteURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	safe := redactRemoteURL(trimmed)
	if trimmed == "" {
		return "", fmt.Errorf("remote URL is empty")
	}

	var rawPath string
	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return "", fmt.Errorf("invalid remote URL %q", safe)
		}
		scheme := strings.ToLower(u.Scheme)
		host := strings.ToLower(u.Hostname())
		port := u.Port()
		if host != DefaultInstance {
			return "", fmt.Errorf("unsupported Git host %q in %q (only %s is supported)", host, safe, DefaultInstance)
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return "", fmt.Errorf("unexpected query or fragment in remote URL %q", safe)
		}
		switch scheme {
		case "https":
			if port != "" && port != "443" {
				return "", fmt.Errorf("unsupported HTTPS port %q in remote URL %q", port, safe)
			}
		case "ssh":
			if port != "" && port != "22" {
				return "", fmt.Errorf("unsupported SSH port %q in remote URL %q", port, safe)
			}
		default:
			return "", fmt.Errorf("unsupported remote scheme %q in %q (use https:// or ssh://)", scheme, safe)
		}
		rawPath = strings.TrimPrefix(u.Path, "/")
	} else if m := scpRemoteRe.FindStringSubmatch(trimmed); m != nil {
		host := strings.ToLower(m[2])
		if host != DefaultInstance {
			return "", fmt.Errorf("unsupported Git host %q in %q (only %s is supported)", host, safe, DefaultInstance)
		}
		rawPath = strings.TrimPrefix(m[3], "/")
	} else {
		return "", fmt.Errorf("unsupported Git remote URL format %q", safe)
	}

	rawPath = strings.TrimSuffix(rawPath, "/")
	rawPath = trimGitSuffix(rawPath)
	owner, repo, err := ValidateSlug(rawPath)
	if err != nil {
		return "", fmt.Errorf("invalid repository path in remote URL %q: %w", safe, err)
	}
	return owner + "/" + repo, nil
}

func trimGitSuffix(p string) string {
	if len(p) >= 4 && strings.EqualFold(p[len(p)-4:], ".git") {
		return p[:len(p)-4]
	}
	return p
}

func redactRemoteURL(raw string) string {
	if strings.Contains(raw, "://") {
		return urlCredRe.ReplaceAllString(raw, "$1://REDACTED@")
	}
	if m := scpRemoteRe.FindStringSubmatch(raw); m != nil {
		return "REDACTED@" + m[2] + ":" + m[3]
	}
	return raw
}

func slugMatchesOrAlias(slug, target string, prevOrigin *archive.Origin) bool {
	if strings.EqualFold(slug, target) {
		return true
	}
	if prevOrigin == nil {
		return false
	}
	if strings.EqualFold(prevOrigin.Slug, slug) && strings.EqualFold(prevOrigin.Slug, target) {
		return true
	}
	// Accept when target equals manifest slug or an alias and slug matches manifest slug or an alias.
	inManifest := func(s string) bool {
		if strings.EqualFold(s, prevOrigin.Slug) {
			return true
		}
		for _, a := range prevOrigin.Aliases {
			if strings.EqualFold(s, a) {
				return true
			}
		}
		return false
	}
	return inManifest(slug) && inManifest(target)
}

func isMissingRemoteErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such remote")
}

// ResolveSource binds CLI source selectors against local Git remotes and an optional prior manifest.
func ResolveSource(ctx context.Context, st *gitstore.Store, opts SourceOptions, prevOrigin *archive.Origin) (ResolvedSource, error) {
	if opts.Remote != "" && opts.Repo != "" {
		return ResolvedSource{}, fmt.Errorf("--remote and --repo are mutually exclusive")
	}

	if opts.Repo != "" {
		owner, repo, err := ValidateSlug(opts.Repo)
		if err != nil {
			return ResolvedSource{}, err
		}
		slug := owner + "/" + repo
		originURL, originErr := st.RemoteURL(ctx, "origin")
		if originErr != nil {
			if !isMissingRemoteErr(originErr) && !opts.AllowSourceMismatch {
				return ResolvedSource{}, fmt.Errorf("%w: unable to inspect origin remote for --repo %s (%v); pass --allow-source-mismatch to override", ErrSourceMismatch, slug, originErr)
			}
		} else {
			originSlug, parseErr := ParseRemoteURL(originURL)
			if parseErr != nil {
				if !opts.AllowSourceMismatch {
					return ResolvedSource{}, fmt.Errorf("%w: unable to parse origin remote for --repo %s (%v); pass --allow-source-mismatch to override", ErrSourceMismatch, slug, parseErr)
				}
			} else if !slugMatchesOrAlias(originSlug, slug, prevOrigin) && !opts.AllowSourceMismatch {
				return ResolvedSource{}, fmt.Errorf("%w: --repo %s does not match origin %s (pass --allow-source-mismatch to override)", ErrSourceMismatch, slug, originSlug)
			}
		}
		return ResolvedSource{Slug: slug, SourceKind: "repo_flag"}, nil
	}

	if opts.Remote != "" {
		rawURL, err := st.RemoteURL(ctx, opts.Remote)
		if err != nil {
			return ResolvedSource{}, err
		}
		slug, err := ParseRemoteURL(rawURL)
		if err != nil {
			return ResolvedSource{}, err
		}
		return ResolvedSource{Slug: slug, SourceKind: "remote"}, nil
	}

	originURL, err := st.RemoteURL(ctx, "origin")
	if err == nil {
		slug, parseErr := ParseRemoteURL(originURL)
		if parseErr != nil {
			return ResolvedSource{}, parseErr
		}
		return ResolvedSource{Slug: slug, SourceKind: "origin"}, nil
	}
	if isMissingRemoteErr(err) && prevOrigin != nil && prevOrigin.Slug != "" {
		owner, repo, valErr := ValidateSlug(prevOrigin.Slug)
		if valErr != nil {
			return ResolvedSource{}, valErr
		}
		return ResolvedSource{Slug: owner + "/" + repo, SourceKind: "manifest"}, nil
	}
	return ResolvedSource{}, fmt.Errorf("unable to resolve GitHub source from origin (%w); pass --remote <name> or --repo <owner/repo>", err)
}
