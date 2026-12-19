package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/curedbylethe/hypomnema/internal/archive"
	"github.com/curedbylethe/hypomnema/internal/github"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

// version is overridable at build time via -ldflags "-X main.version=...".
var version = "v0.1.0-dev"

type cliConfig struct {
	apiBaseURL string
	httpClient *http.Client
}

type commandSummary struct {
	Command          string                       `json:"command"`
	Source           string                       `json:"source"`
	ResolvedSlug     string                       `json:"resolved_slug"`
	RenamedFrom      string                       `json:"renamed_from,omitempty"`
	AccessClass      string                       `json:"access_class"`
	APIVersion       string                       `json:"api_version"`
	AutoPromotedFull bool                         `json:"auto_promoted_full,omitempty"`
	AffectedPRs      []int64                      `json:"affected_prs,omitempty"`
	Stats            github.RequestStats          `json:"stats"`
	Reconciliation   github.ReconciliationSummary `json:"reconciliation"`
	Unconfirmed      int                          `json:"unconfirmed"`
	Publish          gitstore.PublishResult       `json:"publish"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	// Production API origin is hardcoded to prevent credential exfiltration via flags or env.
	return runWithConfig(args, cliConfig{apiBaseURL: github.DefaultAPIBaseURL}, stdout, stderr)
}

func runWithConfig(args []string, cfg cliConfig, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "--version", "-v", "version":
		fmt.Fprintf(stdout, "hypomnema git-forge %s (format v%d)\n", version, archive.FormatVersion)
		return 0
	case "--help", "-h", "help":
		printUsage(stdout)
		return 0
	case "archive":
		return cmdArchive(rest, cfg, stdout, stderr)
	case "sync":
		return cmdSync(rest, cfg, stdout, stderr)
	case "status":
		return cmdStatus(rest, stdout, stderr)
	case "verify":
		return cmdVerify(rest, stdout, stderr)
	case "inspect":
		return cmdInspect(rest, stdout, stderr)
	case "snapshot":
		return cmdSnapshot(rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "git-forge: unknown command %q\n", cmd)
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: git forge <command> [flags]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  archive          Capture an initial full GitHub.com REST baseline into forge-history")
	fmt.Fprintln(w, "  sync             Incrementally synchronize forge-history (--full for reconciliation)")
	fmt.Fprintln(w, "  status           Show archive binding, API/access context, coverage, unconfirmed records, hooks, and push risks")
	fmt.Fprintln(w, "  verify           Verify object integrity, ancestry, schemas, records, and Markdown transcripts")
	fmt.Fprintln(w, "  inspect          Browse archived records offline (list | issue <N> | pr <N> | file <path>)")
	fmt.Fprintln(w, "  snapshot import  Validate and publish a local snapshot fixture directory into forge-history")
	fmt.Fprintln(w, "  version          Print version and archive format version")
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func newProgressReporter(w io.Writer, enabled bool) func(github.ProgressEvent) {
	if !enabled {
		return nil
	}
	return func(ev github.ProgressEvent) {
		fmt.Fprintf(w, "[%s] %s: %s\n", ev.Family, ev.Phase, ev.Message)
	}
}

func cmdArchive(args []string, cfg cliConfig, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("archive", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoDir := fs.String("repo-dir", ".", "Source Git repository directory")
	remote := fs.String("remote", "", "Git remote name pointing to GitHub.com")
	repo := fs.String("repo", "", "Explicit GitHub owner/repo slug (mutually exclusive with --remote)")
	allowMismatch := fs.Bool("allow-source-mismatch", false, "Allow --repo to differ from origin remote")
	ack := fs.Bool("acknowledge-disclosure", false, "Acknowledge that creating forge-history may expose archived content on future broad pushes")
	overlapSec := fs.Int("overlap-seconds", github.DefaultOverlapSeconds, "Incremental overlap window recorded in manifest")
	tokenFile := fs.String("token-file", "", "Optional path to file containing a read-only GitHub token")
	quiet := fs.Bool("quiet", false, "Suppress progress messages")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	overlapSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "overlap-seconds" {
			overlapSet = true
		}
	})
	if *overlapSec < 0 {
		fmt.Fprintln(stderr, "archive error: --overlap-seconds must be >= 0")
		return 2
	}

	ctx, stop := signalContext()
	defer stop()

	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "archive error: %v\n", err)
		return 1
	}
	if err := st.CheckBranchOwnership(ctx); err != nil {
		fmt.Fprintf(stderr, "archive error: %v\n", err)
		return 1
	}
	existingRef, existingOID, err := st.SelectArchiveRef(ctx, "")
	if err != nil {
		fmt.Fprintf(stderr, "archive error: %v\n", err)
		return 1
	}
	if existingOID != "" {
		fmt.Fprintf(stderr, "archive error: archive already exists at %s (%s); use 'git forge sync' or 'git forge sync --full'\n", existingRef, existingOID)
		return 1
	}
	if !*ack {
		fmt.Fprintf(stderr, "archive error: %v: first write creates local branch %s; subsequent broad pushes or mirrors may expose archive history (pass --acknowledge-disclosure)\n", gitstore.ErrDisclosureNotAcknowledged, archive.ArchiveRef)
		return 1
	}

	src, err := github.ResolveSource(ctx, st, github.SourceOptions{
		Remote:              *remote,
		Repo:                *repo,
		AllowSourceMismatch: *allowMismatch,
	}, nil)
	if err != nil {
		fmt.Fprintf(stderr, "archive error: %v\n", err)
		return 1
	}
	tok, tokSrc, err := github.ResolveToken(*tokenFile, os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "archive error: %v\n", err)
		return 1
	}
	if !*quiet && !*asJSON {
		fmt.Fprintf(stderr, "Archiving GitHub %s into %s (ref %s, auth=%s)\n", src.Slug, st.CommonDir, archive.ArchiveRef, tokSrc)
	}

	client, err := github.NewClient(github.ClientOptions{
		BaseURL:    cfg.apiBaseURL,
		Token:      tok,
		UserAgent:  "hypomnema/" + version,
		HTTPClient: cfg.httpClient,
		Progress:   newProgressReporter(stderr, !*quiet && !*asJSON),
	})
	if err != nil {
		fmt.Fprintf(stderr, "archive error: %s\n", github.RedactToken(err.Error(), tok))
		return 1
	}

	res, err := github.CollectBaseline(ctx, client, github.RunOptions{
		RepoSlug:          src.Slug,
		ProducerVersion:   version,
		OverlapSeconds:    *overlapSec,
		OverlapSecondsSet: overlapSet,
	})
	if err != nil {
		fmt.Fprintf(stderr, "archive error: %s\n", github.RedactToken(err.Error(), tok))
		return 1
	}

	empty := ""
	pub, err := st.Publish(ctx, res.Snapshot, gitstore.PublishOptions{
		AcknowledgeDisclosure: true,
		ExpectedParentOID:     &empty,
	})
	if err != nil {
		fmt.Fprintf(stderr, "archive error: %s\n", github.RedactToken(err.Error(), tok))
		return 1
	}

	summary := commandSummary{
		Command:        "archive",
		Source:         src.Slug,
		ResolvedSlug:   res.ResolvedSlug,
		RenamedFrom:    res.RenamedFrom,
		AccessClass:    res.Snapshot.Manifest.Access.Class,
		APIVersion:     res.Snapshot.Manifest.APIVersion,
		Stats:          res.Stats,
		Reconciliation: res.Reconciliation,
		Unconfirmed:    len(res.Snapshot.Manifest.Unconfirmed),
		Publish:        pub,
	}
	return printCommandSummary(summary, stdout, stderr, *asJSON)
}

func cmdSync(args []string, cfg cliConfig, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	full := fs.Bool("full", false, "Run full reconciliation including all PR reviews and absent-record probes")
	repoDir := fs.String("repo-dir", ".", "Source Git repository directory")
	remote := fs.String("remote", "", "Git remote name pointing to GitHub.com")
	repo := fs.String("repo", "", "Explicit GitHub owner/repo slug (mutually exclusive with --remote)")
	allowMismatch := fs.Bool("allow-source-mismatch", false, "Allow --repo to differ from origin remote")
	allowOwnerChange := fs.Bool("allow-owner-change", false, "Explicitly authorize origin owner_id or visibility changes")
	overlapSec := fs.Int("overlap-seconds", github.DefaultOverlapSeconds, "Incremental overlap window in seconds")
	tokenFile := fs.String("token-file", "", "Optional path to file containing a read-only GitHub token")
	quiet := fs.Bool("quiet", false, "Suppress progress messages")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	overlapSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "overlap-seconds" {
			overlapSet = true
		}
	})
	if *overlapSec < 0 {
		fmt.Fprintln(stderr, "sync error: --overlap-seconds must be >= 0")
		return 2
	}

	ctx, stop := signalContext()
	defer stop()

	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "sync error: %v\n", err)
		return 1
	}
	if err := st.CheckBranchOwnership(ctx); err != nil {
		fmt.Fprintf(stderr, "sync error: %v\n", err)
		return 1
	}
	_, baseOID, prevSnap, err := st.LoadSnapshot(ctx, "")
	if err != nil {
		fmt.Fprintf(stderr, "sync error: %v\n", err)
		return 1
	}
	if baseOID == "" || prevSnap == nil {
		fmt.Fprintln(stderr, "sync error: archive not initialized; run 'git forge archive --acknowledge-disclosure' first")
		return 1
	}

	// Fail fast on remote-tracking divergence or staleness before spending API quota.
	if status, sErr := st.Status(ctx, ""); sErr == nil {
		if status.SyncState == "local_behind" {
			fmt.Fprintf(stderr, "sync error: %v\n", gitstore.ErrLocalBehindRemote)
			return 1
		}
		if status.SyncState == "diverged" {
			fmt.Fprintf(stderr, "sync error: %v\n", gitstore.ErrDivergedHistory)
			return 1
		}
	}

	src, err := github.ResolveSource(ctx, st, github.SourceOptions{
		Remote:              *remote,
		Repo:                *repo,
		AllowSourceMismatch: *allowMismatch,
	}, &prevSnap.Manifest.Origin)
	if err != nil {
		fmt.Fprintf(stderr, "sync error: %v\n", err)
		return 1
	}
	tok, tokSrc, err := github.ResolveToken(*tokenFile, os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "sync error: %v\n", err)
		return 1
	}
	modeLabel := "incremental"
	if *full {
		modeLabel = "full"
	}
	if !*quiet && !*asJSON {
		fmt.Fprintf(stderr, "Syncing (%s) GitHub %s into %s (base %s, auth=%s)\n", modeLabel, src.Slug, st.CommonDir, shortOID(baseOID), tokSrc)
	}

	client, err := github.NewClient(github.ClientOptions{
		BaseURL:    cfg.apiBaseURL,
		Token:      tok,
		UserAgent:  "hypomnema/" + version,
		HTTPClient: cfg.httpClient,
		Progress:   newProgressReporter(stderr, !*quiet && !*asJSON),
	})
	if err != nil {
		fmt.Fprintf(stderr, "sync error: %s\n", github.RedactToken(err.Error(), tok))
		return 1
	}

	res, err := github.Sync(ctx, client, prevSnap, github.RunOptions{
		RepoSlug:                     src.Slug,
		ProducerVersion:              version,
		Full:                         *full,
		OverlapSeconds:               *overlapSec,
		OverlapSecondsSet:            overlapSet,
		AllowOwnerOrVisibilityChange: *allowOwnerChange,
	})
	if err != nil {
		fmt.Fprintf(stderr, "sync error: %s\n", github.RedactToken(err.Error(), tok))
		return 1
	}

	pub, err := st.Publish(ctx, res.Snapshot, gitstore.PublishOptions{
		AllowOwnerOrVisibilityChange: *allowOwnerChange,
		ExpectedParentOID:            &baseOID,
	})
	if err != nil {
		fmt.Fprintf(stderr, "sync error: %s\n", github.RedactToken(err.Error(), tok))
		return 1
	}

	summary := commandSummary{
		Command:          "sync",
		Source:           src.Slug,
		ResolvedSlug:     res.ResolvedSlug,
		RenamedFrom:      res.RenamedFrom,
		AccessClass:      res.Snapshot.Manifest.Access.Class,
		APIVersion:       res.Snapshot.Manifest.APIVersion,
		AutoPromotedFull: res.AutoPromotedFull,
		AffectedPRs:      res.AffectedPRs,
		Stats:            res.Stats,
		Reconciliation:   res.Reconciliation,
		Unconfirmed:      len(res.Snapshot.Manifest.Unconfirmed),
		Publish:          pub,
	}
	return printCommandSummary(summary, stdout, stderr, *asJSON)
}

func printCommandSummary(s commandSummary, stdout, stderr io.Writer, asJSON bool) int {
	if asJSON {
		if err := writeJSON(stdout, s); err != nil {
			fmt.Fprintf(stderr, "%s error: %v\n", s.Command, err)
			return 1
		}
		return 0
	}
	if !s.Publish.Changed {
		fmt.Fprintf(stdout, "No changes; archive tip remains %s (requests=%d)\n", s.Publish.TipOID, s.Stats.TotalRequests)
	} else {
		fmt.Fprintf(stdout, "Published %s (tree %s, requests=%d, subtrees reused=%d, created=%d)\n",
			s.Publish.TipOID, s.Publish.TreeOID, s.Stats.TotalRequests, s.Publish.SubtreesReused, s.Publish.SubtreesCreated)
	}
	if s.RenamedFrom != "" {
		fmt.Fprintf(stdout, "Repository renamed: %s -> %s (prior slug recorded in aliases)\n", s.RenamedFrom, s.ResolvedSlug)
	}
	if s.AutoPromotedFull {
		fmt.Fprintln(stdout, "Promoted to full scan because access class upgraded.")
	}
	if s.Publish.SeededFromRemote != "" {
		fmt.Fprintf(stdout, "Continued from remote-tracking ref %s\n", s.Publish.SeededFromRemote)
	}
	if len(s.AffectedPRs) > 0 {
		fmt.Fprintf(stdout, "Affected PRs refreshed: %d\n", len(s.AffectedPRs))
	}
	if s.Reconciliation.Probed > 0 || s.Reconciliation.AbsentLabels > 0 || s.Reconciliation.ClearedUnconfirmed > 0 {
		fmt.Fprintf(stdout, "Reconciliation: probed=%d recovered=%d deleted_410=%d transferred=%d unavailable=%d absent_labels=%d cleared=%d\n",
			s.Reconciliation.Probed, s.Reconciliation.Recovered, s.Reconciliation.Deleted410,
			s.Reconciliation.Transferred301, s.Reconciliation.Unavailable404, s.Reconciliation.AbsentLabels,
			s.Reconciliation.ClearedUnconfirmed)
	}
	fmt.Fprintf(stdout, "Unconfirmed: %d\n", s.Unconfirmed)
	for _, w := range s.Publish.Warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}
	return 0
}

func shortOID(oid string) string {
	if len(oid) > 12 {
		return oid[:12]
	}
	return oid
}

func formatCoverageLine(fam string, cov archive.FamilyCoverage) string {
	extra := ""
	if cov.Pages != nil {
		extra += fmt.Sprintf(" pages=%d", *cov.Pages)
	}
	if cov.Seen != nil {
		extra += fmt.Sprintf(" seen=%d", *cov.Seen)
	}
	if cov.ParentsScanned != nil && cov.KnownParents != nil {
		extra += fmt.Sprintf(" parents=%d/%d", *cov.ParentsScanned, *cov.KnownParents)
	}
	if cov.LastFull != nil {
		extra += " last_full=" + *cov.LastFull
	}
	if cov.Checkpoint != nil {
		extra += " checkpoint=" + *cov.Checkpoint
	}
	if cov.ExclusionReason != nil {
		extra += " excluded=" + *cov.ExclusionReason
	}
	return fmt.Sprintf("  %-15s mode=%-16s stored=%d gaps=%d%s", fam, cov.Mode, cov.Stored, cov.RecoveredGaps, extra)
}

func needsFullFreshnessHint(coverage map[string]archive.FamilyCoverage) bool {
	for _, fam := range archive.RequiredCoverageFamilies {
		cov, ok := coverage[fam]
		if !ok || cov.Mode == "excluded" {
			continue
		}
		if cov.Mode == "affected_parents" || cov.Mode == "since" {
			return true
		}
	}
	return false
}

func cmdStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoDir := fs.String("repo-dir", ".", "Source Git repository directory")
	ref := fs.String("ref", "", "Optional explicit archive ref to inspect")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx := context.Background()
	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "status error: %v\n", err)
		return 1
	}
	rep, err := st.Status(ctx, *ref)
	if err != nil {
		fmt.Fprintf(stderr, "status error: %v\n", err)
		return 1
	}
	if *asJSON {
		if err := writeJSON(stdout, rep); err != nil {
			fmt.Fprintf(stderr, "status error: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprintf(stdout, "Repository: %s\n", rep.RepoDir)
	fmt.Fprintf(stdout, "Common dir: %s\n", rep.CommonDir)
	fmt.Fprintf(stdout, "Target ref: %s\n", rep.TargetRef)
	fmt.Fprintf(stdout, "Sync state: %s\n", rep.SyncState)
	if rep.LocalTip != "" {
		fmt.Fprintf(stdout, "Local tip:  %s\n", rep.LocalTip)
	}
	for _, rc := range rep.RemoteArchives {
		fmt.Fprintf(stdout, "Remote ref: %s (%s)\n", rc.Ref, rc.OID)
	}
	if rep.Origin != nil {
		fmt.Fprintf(stdout, "Origin:     %s/%s %s (repo_id=%s, owner_id=%s, visibility=%s)\n",
			rep.Origin.Provider, rep.Origin.Instance, rep.Origin.Slug,
			rep.Origin.RepositoryID, rep.Origin.OwnerID, rep.Origin.Visibility)
		if len(rep.Origin.Aliases) > 0 {
			fmt.Fprintf(stdout, "Aliases:    %s\n", strings.Join(rep.Origin.Aliases, ", "))
		}
		fmt.Fprintf(stdout, "Format:     v%d\n", rep.FormatVersion)
	}
	if rep.APIVersion != "" {
		fmt.Fprintf(stdout, "API ver:    %s\n", rep.APIVersion)
	}
	if rep.Access != nil {
		fmt.Fprintf(stdout, "Access:     %s (has_issues=%t, has_pull_requests=%t)\n",
			rep.Access.Class, rep.Access.Features.HasIssues, rep.Access.Features.HasPullRequests)
	}
	if rep.Run != nil {
		fmt.Fprintf(stdout, "Latest run: %s (%s to %s, overlap=%ds)\n",
			rep.Run.Mode, rep.Run.Start, rep.Run.End, rep.Run.OverlapSeconds)
	}
	if len(rep.Coverage) > 0 {
		fmt.Fprintln(stdout, "Coverage:")
		for _, fam := range archive.RequiredCoverageFamilies {
			cov, ok := rep.Coverage[fam]
			if !ok {
				continue
			}
			fmt.Fprintln(stdout, formatCoverageLine(fam, cov))
		}
		if needsFullFreshnessHint(rep.Coverage) {
			fmt.Fprintln(stdout, "Freshness:  incremental coverage present; run 'git forge sync --full' periodically to reconcile untouched reviews and absent records")
		}
	}
	fmt.Fprintf(stdout, "Unconfirmed: %d\n", len(rep.Unconfirmed))
	for _, u := range rep.Unconfirmed {
		fmt.Fprintf(stdout, "  - %s (%s since %s): %s\n", u.Path, u.Reason, u.Since, u.Evidence)
	}
	if len(rep.Limitations) > 0 {
		fmt.Fprintf(stdout, "Limitations: %s\n", strings.Join(rep.Limitations, ", "))
	}
	if len(rep.ActiveHooks) > 0 {
		fmt.Fprintf(stdout, "Active reference-transaction hooks: %d\n", len(rep.ActiveHooks))
		for _, h := range rep.ActiveHooks {
			fmt.Fprintf(stdout, "  - %s\n", h)
		}
	}
	if len(rep.PushRisks) > 0 {
		fmt.Fprintln(stdout, "Push-risk warnings:")
		for _, r := range rep.PushRisks {
			fmt.Fprintf(stdout, "  - [%s] %s\n", r.Kind, r.Message)
		}
	}
	return 0
}

func cmdVerify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoDir := fs.String("repo-dir", ".", "Source Git repository directory")
	ref := fs.String("ref", "", "Optional explicit archive ref to verify")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx := context.Background()
	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "verify error: %v\n", err)
		return 1
	}
	rep, _ := st.Verify(ctx, *ref)
	if *asJSON {
		if err := writeJSON(stdout, rep); err != nil {
			fmt.Fprintf(stderr, "verify error: %v\n", err)
			return 1
		}
		if !rep.IntegrityOK {
			return 1
		}
		return 0
	}

	state := "FAIL"
	if rep.IntegrityOK {
		state = "PASS"
	}
	fmt.Fprintf(stdout, "Integrity: %s\n", state)
	fmt.Fprintf(stdout, "Ref:       %s\n", rep.Ref)
	if rep.TipOID != "" {
		fmt.Fprintf(stdout, "Tip:       %s\n", rep.TipOID)
	}
	if rep.RootOID != "" {
		fmt.Fprintf(stdout, "Root:      %s (%d commits)\n", rep.RootOID, rep.CommitCount)
	}
	if rep.Origin != nil {
		fmt.Fprintf(stdout, "Origin:    %s/%s %s (repo_id=%s, visibility=%s)\n",
			rep.Origin.Provider, rep.Origin.Instance, rep.Origin.Slug, rep.Origin.RepositoryID, rep.Origin.Visibility)
		if len(rep.Origin.Aliases) > 0 {
			fmt.Fprintf(stdout, "Aliases:   %s\n", strings.Join(rep.Origin.Aliases, ", "))
		}
	}
	if rep.APIVersion != "" {
		fmt.Fprintf(stdout, "API ver:   %s\n", rep.APIVersion)
	}
	if rep.Access != nil {
		fmt.Fprintf(stdout, "Access:    %s (has_issues=%t, has_pull_requests=%t)\n",
			rep.Access.Class, rep.Access.Features.HasIssues, rep.Access.Features.HasPullRequests)
	}
	fmt.Fprintf(stdout, "Shallow:   %t\n", rep.Shallow)
	fmt.Fprintf(stdout, "Partial:   %t\n", rep.PartialClone)
	if rep.HasAdditiveFields {
		fmt.Fprintf(stdout, "Additive unknown fields preserved in: %s\n", strings.Join(rep.AdditiveFiles, ", "))
	}
	for _, msg := range rep.IntegrityErrors {
		fmt.Fprintf(stdout, "  error: %s\n", msg)
	}

	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "Coverage / Completeness (distinct from integrity):")
	if rep.RunMode != "" {
		fmt.Fprintf(stdout, "  Run mode:    %s\n", rep.RunMode)
	}
	for _, fam := range archive.RequiredCoverageFamilies {
		cov, ok := rep.Coverage[fam]
		if !ok {
			continue
		}
		fmt.Fprintln(stdout, formatCoverageLine(fam, cov))
	}
	if needsFullFreshnessHint(rep.Coverage) {
		fmt.Fprintln(stdout, "  Freshness:   incremental coverage present; run 'git forge sync --full' periodically")
	}
	fmt.Fprintf(stdout, "  Unconfirmed: %d\n", rep.UnconfirmedCount)
	if len(rep.Limitations) > 0 {
		fmt.Fprintf(stdout, "  Limitations: %s\n", strings.Join(rep.Limitations, ", "))
	}
	if !rep.IntegrityOK {
		return 1
	}
	return 0
}

func cmdInspect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoDir := fs.String("repo-dir", ".", "Source Git repository directory")
	ref := fs.String("ref", "", "Optional explicit archive ref to inspect")
	asJSON := fs.Bool("json", false, "Emit canonical JSON record instead of Markdown transcript")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	sub := "list"
	if len(pos) > 0 {
		sub = pos[0]
	}

	ctx := context.Background()
	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "inspect error: %v\n", err)
		return 1
	}

	switch sub {
	case "list":
		items, err := st.ListItems(ctx, *ref)
		if err != nil {
			fmt.Fprintf(stderr, "inspect error: %v\n", err)
			return 1
		}
		if *asJSON {
			if err := writeJSON(stdout, items); err != nil {
				fmt.Fprintf(stderr, "inspect error: %v\n", err)
				return 1
			}
			return 0
		}
		for _, line := range items {
			fmt.Fprintln(stdout, line)
		}
		return 0

	case "issue", "pr":
		if len(pos) != 2 {
			fmt.Fprintf(stderr, "usage: git forge inspect %s <number>\n", sub)
			return 2
		}
		num, err := strconv.ParseInt(pos[1], 10, 64)
		if err != nil || num <= 0 {
			fmt.Fprintf(stderr, "inspect error: invalid %s number %q\n", sub, pos[1])
			return 2
		}
		var path string
		if sub == "issue" {
			if *asJSON {
				path = archive.IssueRecordPath(num)
			} else {
				path = archive.IssueReadmePath(num)
			}
		} else {
			if *asJSON {
				path = archive.PullRecordPath(num)
			} else {
				path = archive.PullReadmePath(num)
			}
		}
		raw, err := st.ReadFile(ctx, *ref, path)
		if err != nil {
			fmt.Fprintf(stderr, "inspect error: %v\n", err)
			return 1
		}
		_, _ = stdout.Write(raw)
		return 0

	case "file":
		if len(pos) != 2 {
			fmt.Fprintln(stderr, "usage: git forge inspect file <archive-path>")
			return 2
		}
		raw, err := st.ReadFile(ctx, *ref, pos[1])
		if err != nil {
			fmt.Fprintf(stderr, "inspect error: %v\n", err)
			return 1
		}
		_, _ = stdout.Write(raw)
		return 0

	default:
		fmt.Fprintf(stderr, "inspect: unknown subcommand %q (expected list, issue, pr, or file)\n", sub)
		return 2
	}
}

func cmdSnapshot(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "import" {
		fmt.Fprintln(stderr, "usage: git forge snapshot import --from <dir> [--repo-dir <dir>] [--acknowledge-disclosure] [--allow-owner-change] [--json]")
		return 2
	}
	fs := flag.NewFlagSet("snapshot import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fromDir := fs.String("from", "", "Path to canonical JSON snapshot fixture directory")
	repoDir := fs.String("repo-dir", ".", "Source Git repository directory")
	ack := fs.Bool("acknowledge-disclosure", false, "Acknowledge that creating forge-history may expose archived content on future broad pushes")
	allowChange := fs.Bool("allow-owner-change", false, "Explicitly authorize origin owner_id or visibility changes")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *fromDir == "" {
		fmt.Fprintln(stderr, "snapshot import: --from <dir> is required")
		return 2
	}

	snap, err := archive.LoadFixtureDir(*fromDir)
	if err != nil {
		fmt.Fprintf(stderr, "snapshot import error: %v\n", err)
		return 1
	}

	ctx := context.Background()
	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "snapshot import error: %v\n", err)
		return 1
	}
	res, err := st.Publish(ctx, snap, gitstore.PublishOptions{
		AcknowledgeDisclosure:        *ack,
		AllowOwnerOrVisibilityChange: *allowChange,
	})
	if err != nil {
		fmt.Fprintf(stderr, "snapshot import error: %v\n", err)
		return 1
	}

	if *asJSON {
		if err := writeJSON(stdout, res); err != nil {
			fmt.Fprintf(stderr, "snapshot import error: %v\n", err)
			return 1
		}
		return 0
	}
	if !res.Changed {
		fmt.Fprintf(stdout, "No changes; archive tip remains %s\n", res.TipOID)
		for _, w := range res.Warnings {
			fmt.Fprintf(stderr, "warning: %s\n", w)
		}
		return 0
	}
	fmt.Fprintf(stdout, "Published %s (tree %s, subtrees reused=%d, created=%d)\n",
		res.TipOID, res.TreeOID, res.SubtreesReused, res.SubtreesCreated)
	if res.SeededFromRemote != "" {
		fmt.Fprintf(stdout, "Continued from remote-tracking ref %s\n", res.SeededFromRemote)
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}
	return 0
}
