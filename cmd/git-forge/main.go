package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/curedbylethe/hypomnema/internal/archive"
	"github.com/curedbylethe/hypomnema/internal/github"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

// Build metadata overridable at build time via -ldflags.
var (
	version   = "v0.2.0-dev"
	commit    = ""
	buildDate = ""
)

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
		if len(rest) != 0 {
			fmt.Fprintf(stderr, "%s error: unexpected argument %q\n", cmd, rest[0])
			return 2
		}
		fmt.Fprintln(stdout, formatVersion())
		return 0
	case "--help", "-h":
		if len(rest) != 0 {
			fmt.Fprintf(stderr, "%s error: unexpected argument %q\n", cmd, rest[0])
			return 2
		}
		printUsage(stdout)
		return 0
	case "help":
		if len(rest) == 0 {
			printUsage(stdout)
			return 0
		}
		if rest[0] == "-h" || rest[0] == "--help" {
			if len(rest) > 1 {
				fmt.Fprintf(stderr, "help error: unexpected argument %q\n", rest[1])
				return 2
			}
			printUsage(stdout)
			return 0
		}
		if len(rest) > 1 {
			fmt.Fprintf(stderr, "help error: unexpected argument %q\n", rest[1])
			return 2
		}
		if err := printCommandHelp(stdout, rest[0]); err != nil {
			fmt.Fprintf(stderr, "git-forge: %v\n", err)
			printUsage(stderr)
			return 2
		}
		return 0
	case "archive":
		return cmdArchive(rest, cfg, stdout, stderr)
	case "sync":
		return cmdSync(rest, cfg, stdout, stderr)
	case "status":
		return cmdStatus(rest, stdout, stderr)
	case "verify":
		return cmdVerify(rest, stdout, stderr)
	case "diff":
		return cmdDiff(rest, stdout, stderr)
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

func formatVersion() string {
	var meta []string
	meta = append(meta, fmt.Sprintf("format v%d", archive.FormatVersion))
	if commit != "" {
		meta = append(meta, "commit "+shortOID(commit))
	}
	if buildDate != "" {
		meta = append(meta, "built "+buildDate)
	}
	return fmt.Sprintf("hypomnema git-forge %s (%s)", version, strings.Join(meta, ", "))
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: git forge <command> [flags]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  archive          Capture an initial full GitHub.com REST baseline into forge-history")
	fmt.Fprintln(w, "  sync             Incrementally synchronize forge-history (--full for reconciliation)")
	fmt.Fprintln(w, "  status           Show archive binding, freshness, coverage, uncertainty, hooks, and push risks")
	fmt.Fprintln(w, "  verify           Verify object integrity, ancestry, schemas, records, and Markdown transcripts")
	fmt.Fprintln(w, "  diff             Compare two archived snapshots offline")
	fmt.Fprintln(w, "  inspect          Browse archived records offline (list | issue <N> | pr <N> | file <path>)")
	fmt.Fprintln(w, "  snapshot import  Validate and publish a local snapshot fixture directory into forge-history")
	fmt.Fprintln(w, "  version          Print version and archive format version")
	fmt.Fprintln(w, "  help [command]   Show help for a command")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Run 'git forge help <command>' or 'git forge <command> --help' for command details.")
}

func printCommandHelp(w io.Writer, cmd string) error {
	switch cmd {
	case "archive":
		fmt.Fprintln(w, "usage: git forge archive --acknowledge-disclosure [flags]")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Capture an initial full GitHub.com REST (2026-03-10) baseline. Default branch: forge-history.")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Flags:")
		fmt.Fprintln(w, "  --acknowledge-disclosure  Required on first write; future broad pushes may expose archive history")
		fmt.Fprintln(w, "  --acknowledge-shared-repo-risk <full-ref>")
		fmt.Fprintln(w, "                            Acknowledge shared Jujutsu repository risk for this exact ref and operation only")
		fmt.Fprintln(w, "  --repo-dir <dir>          Source Git repository directory (default \".\")")
		fmt.Fprintln(w, "  --archive-name <name>     Select forge-history-<name> (lowercase letters, digits, hyphens)")
		fmt.Fprintln(w, "  --remote <name>           Git remote name pointing to GitHub.com")
		fmt.Fprintln(w, "  --repo <owner/repo>       Explicit GitHub slug (mutually exclusive with --remote)")
		fmt.Fprintln(w, "  --allow-source-mismatch   Allow --repo to differ from origin remote")
		fmt.Fprintln(w, "  --overlap-seconds <n>     Incremental overlap window recorded in manifest (default 300)")
		fmt.Fprintln(w, "  --token-file <path>       Read-only GitHub token file (overrides env vars)")
		fmt.Fprintln(w, "  --quiet                   Suppress progress output on stderr")
		fmt.Fprintln(w, "  --json                    Emit JSON summary on stdout")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Auth (optional): --token-file, HYPOMNEMA_GITHUB_TOKEN, GITHUB_TOKEN, or GH_TOKEN.")
		fmt.Fprintln(w, "Safety: Never pushes, fetches, edits .git/config, installs hooks, or touches source refs.")
		return nil
	case "sync":
		fmt.Fprintln(w, "usage: git forge sync [--full] [flags]")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Synchronize an existing GitHub.com REST (2026-03-10) archive. Default branch: forge-history.")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Flags:")
		fmt.Fprintln(w, "  --full                    Reconcile all PR reviews and probe absent records")
		fmt.Fprintln(w, "  --repo-dir <dir>          Source Git repository directory (default \".\")")
		fmt.Fprintln(w, "  --archive-name <name>     Select forge-history-<name> (lowercase letters, digits, hyphens)")
		fmt.Fprintln(w, "  --remote <name>           Git remote name pointing to GitHub.com")
		fmt.Fprintln(w, "  --repo <owner/repo>       Explicit GitHub slug (mutually exclusive with --remote)")
		fmt.Fprintln(w, "  --allow-source-mismatch   Allow --repo to differ from origin remote")
		fmt.Fprintln(w, "  --allow-owner-change      Authorize origin owner_id or visibility changes")
		fmt.Fprintln(w, "  --acknowledge-shared-repo-risk <full-ref>")
		fmt.Fprintln(w, "                            Acknowledge shared Jujutsu repository risk for this exact ref and operation only")
		fmt.Fprintln(w, "  --overlap-seconds <n>     Incremental overlap window in seconds (default 300)")
		fmt.Fprintln(w, "  --token-file <path>       Read-only GitHub token file (overrides env vars)")
		fmt.Fprintln(w, "  --quiet                   Suppress progress output on stderr")
		fmt.Fprintln(w, "  --json                    Emit JSON summary on stdout")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Auth (optional): --token-file, HYPOMNEMA_GITHUB_TOKEN, GITHUB_TOKEN, or GH_TOKEN.")
		return nil
	case "status":
		fmt.Fprintln(w, "usage: git forge status [flags]")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Show offline archive identity, sync state, freshness, coverage, uncertainty, exclusions, shared repository markers, hooks, and push risks.")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Flags:")
		fmt.Fprintln(w, "  --repo-dir <dir>  Source Git repository directory (default \".\")")
		fmt.Fprintln(w, "  --ref <ref>       Explicit archive ref to inspect")
		fmt.Fprintln(w, "  --all             List local and cached tracking archive refs")
		fmt.Fprintln(w, "  --json            Emit JSON report on stdout")
		return nil
	case "verify":
		fmt.Fprintln(w, "usage: git forge verify [flags]")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Verify archive integrity (objects, ancestry, schemas, JSON, relations, Markdown) separately from coverage.")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Flags:")
		fmt.Fprintln(w, "  --repo-dir <dir>  Source Git repository directory (default \".\")")
		fmt.Fprintln(w, "  --ref <ref>       Explicit archive ref to verify")
		fmt.Fprintln(w, "  --json            Emit JSON report on stdout")
		return nil
	case "diff":
		fmt.Fprintln(w, "usage: git forge diff [flags] [<commit> <commit>]")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Compare archived observations offline, from the first commit to the second.")
		fmt.Fprintln(w, "Defaults to the selected tip's first parent and tip, or empty and the initial capture.")
		fmt.Fprintln(w, "Use commit IDs or the selected ref, optionally followed by ^ or ~N.")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Flags:")
		fmt.Fprintln(w, "  --repo-dir <dir>  Source Git repository directory (default \".\")")
		fmt.Fprintln(w, "  --ref <ref>       Select a full archive ref for both commits")
		fmt.Fprintln(w, "  --issue <N>       Show only issue N (mutually exclusive with --pr)")
		fmt.Fprintln(w, "  --pr <N>          Show only pull request N")
		fmt.Fprintln(w, "  --json            Emit a JSON report with snapshot coverage")
		return nil
	case "inspect":
		fmt.Fprintln(w, "usage: git forge inspect [flags] <list | issue <N> | pr <N> | file <path>>")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Browse archived records offline without modifying the working tree.")
		fmt.Fprintln(w, "Flags may appear before or after the subcommand and arguments.")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Flags:")
		fmt.Fprintln(w, "  --repo-dir <dir>  Source Git repository directory (default \".\")")
		fmt.Fprintln(w, "  --ref <ref>       Explicit archive ref to inspect")
		fmt.Fprintln(w, "  --json            Emit canonical JSON instead of Markdown transcript")
		return nil
	case "snapshot":
		fmt.Fprintln(w, "usage: git forge snapshot import --from <dir> [flags]")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Validate and publish a local canonical JSON snapshot fixture directory into the selected archive ref (refs/heads/forge-history by default).")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Flags:")
		fmt.Fprintln(w, "  --from <dir>              Snapshot fixture directory (required)")
		fmt.Fprintln(w, "  --repo-dir <dir>          Source Git repository directory (default \".\")")
		fmt.Fprintln(w, "  --archive-name <name>     Select forge-history-<name> (lowercase letters, digits, hyphens)")
		fmt.Fprintln(w, "  --acknowledge-disclosure  Required on first write")
		fmt.Fprintln(w, "  --acknowledge-shared-repo-risk <full-ref>")
		fmt.Fprintln(w, "                            Acknowledge shared Jujutsu repository risk for this exact ref and operation only")
		fmt.Fprintln(w, "  --allow-owner-change      Authorize origin owner_id or visibility changes")
		fmt.Fprintln(w, "  --json                    Emit JSON result on stdout")
		return nil
	case "version":
		fmt.Fprintln(w, "usage: git forge version")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Print Hypomnema CLI version and archive format version.")
		return nil
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func parseCommandFlags(fs *flag.FlagSet, args []string, cmd string, stdout, stderr io.Writer) (done bool, code int) {
	// Suppress Go's automatic flag.Usage write on -h/--help so stdout carries our clean help alone.
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_ = printCommandHelp(stdout, cmd)
			return true, 0
		}
		return true, 2
	}
	return false, 0
}

func rejectExtraArgs(cmd string, pos []string, stderr io.Writer) bool {
	if len(pos) == 0 {
		return false
	}
	fmt.Fprintf(stderr, "%s error: unexpected positional argument %q\n", cmd, pos[0])
	if (cmd == "archive" || cmd == "sync") && strings.Contains(pos[0], "/") {
		fmt.Fprintf(stderr, "hint: use --repo %s to specify a GitHub repository explicitly\n", pos[0])
	}
	return true
}

func reorderReadArgs(args []string, extra ...string) []string {
	var flags, pos []string
	valueFlags := map[string]bool{
		"--repo-dir": true, "-repo-dir": true,
		"--ref": true, "-ref": true,
	}
	for _, name := range extra {
		valueFlags["--"+name], valueFlags["-"+name] = true, true
	}
	boolFlags := map[string]bool{
		"--json": true, "-json": true,
		"--help": true, "-help": true, "-h": true,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		name, _, assigned := strings.Cut(a, "=")
		if boolFlags[a] || assigned && (name == "--json" || name == "-json" || valueFlags[name]) {
			flags = append(flags, a)
			continue
		}
		if valueFlags[a] && i+1 < len(args) {
			flags = append(flags, a, args[i+1])
			i++
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

var limitationDescriptions = map[string]string{
	"non_atomic_remote_scan":                  "GitHub REST has no shared snapshot token across endpoints.",
	"no_edit_backfill":                        "Historical comment/body edits made between runs are not backfilled.",
	"no_thread_resolution":                    "REST does not expose GraphQL review-thread resolution state.",
	"partial_review_coverage_since_last_full": "Incremental sync refreshed reviews on affected PRs only. Run a full sync with the archive and source selections for this history.",
	"provider_comment_count_discrepancy":      "GitHub reported a higher issue comment count than both /comments and /timeline exposed (e.g., hidden or deleted comments).",
}

func oldestNonExcludedLastFull(coverage map[string]archive.FamilyCoverage) string {
	oldest := ""
	for _, fam := range archive.RequiredCoverageFamilies {
		cov, ok := coverage[fam]
		if !ok || cov.Mode == "excluded" || cov.LastFull == nil {
			continue
		}
		if oldest == "" || *cov.LastFull < oldest {
			oldest = *cov.LastFull
		}
	}
	return oldest
}

func formatExcludedFamilies(excluded map[string]string) string {
	if len(excluded) == 0 {
		return ""
	}
	keys := make([]string, 0, len(excluded))
	for k := range excluded {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s (%s)", k, excluded[k]))
	}
	return strings.Join(parts, ", ")
}

func formatReasonCounts(byReason map[string]int) string {
	if len(byReason) == 0 {
		return ""
	}
	keys := make([]string, 0, len(byReason))
	for k := range byReason {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, byReason[k]))
	}
	return strings.Join(parts, ", ")
}

func actionableHint(err error, accessClass string) string {
	switch {
	case errors.Is(err, gitstore.ErrDisclosureNotAcknowledged):
		return "review push-risk warnings above, then re-run with --acknowledge-disclosure"
	case errors.Is(err, gitstore.ErrSharedRepositoryNotAcknowledged):
		return "review shared Jujutsu repository markers with 'git forge status', then re-run with --acknowledge-shared-repo-risk <full-ref> for this operation only"
	case errors.Is(err, gitstore.ErrSharedRepositoryChanged):
		return "shared repository markers or cached peers changed mid-run; inspect 'git forge status' and retry"
	case errors.Is(err, github.ErrAuthFailed):
		return "check that your GitHub token is valid, unexpired, and supplied via --token-file or HYPOMNEMA_GITHUB_TOKEN/GITHUB_TOKEN/GH_TOKEN"
	case errors.Is(err, github.ErrForbidden):
		return "verify read-only repository, issues, and pull requests permissions for your token"
	case errors.Is(err, github.ErrSSORequired):
		return "authorize your token for the organization's SAML SSO before retrying"
	case errors.Is(err, github.ErrRateLimitExhausted):
		if accessClass == "anonymous" || accessClass == "" {
			return "anonymous GitHub limit is 60 req/hr; supply a read-only token via --token-file or GITHUB_TOKEN"
		}
		return "wait for the GitHub rate-limit reset window and retry"
	case errors.Is(err, github.ErrAccessDowngraded):
		return "supply a read-only token matching the previous authenticated access class"
	case errors.Is(err, github.ErrSourceMismatch):
		return "check origin remote URL or pass --allow-source-mismatch to override intentionally"
	case errors.Is(err, gitstore.ErrReauthorizationRequired):
		return "confirm the new repository owner or visibility, then re-run with --allow-owner-change"
	case errors.Is(err, gitstore.ErrLocalBehindRemote):
		return "fetch and fast-forward the selected archive branch manually from the reviewed remote before syncing"
	case errors.Is(err, gitstore.ErrDivergedHistory):
		return "reconcile the selected archive tips manually before writing; inspect with 'git forge status --all'"
	case errors.Is(err, gitstore.ErrConcurrentModification):
		return "the selected archive changed mid-run; retry with the same archive selection"
	case errors.Is(err, gitstore.ErrLockContention):
		return "wait for the active Git operation to finish or inspect stale .lock files manually (Hypomnema never deletes locks)"
	case errors.Is(err, gitstore.ErrBranchCheckedOut):
		return "switch HEAD and worktrees away from the selected archive branch before writing"
	case errors.Is(err, gitstore.ErrHookRejected):
		return "inspect repository reference-transaction hooks reported by 'git forge status'"
	case errors.Is(err, gitstore.ErrSymbolicRef):
		return "replace the reported symbolic ref with a direct archive ref or remove it before retrying"
	case errors.Is(err, gitstore.ErrInvalidArchive):
		return "run 'git forge status --all' or 'git forge verify --ref <ref>' to inspect the archive"
	case errors.Is(err, gitstore.ErrMissingObjects):
		return "fetch the missing archive objects from the reviewed remote or restore from a backup, then re-run 'git forge verify'"
	case errors.Is(err, github.ErrNotFound):
		return "check the repository slug and token read access, and confirm the requested record or endpoint still exists"
	case errors.Is(err, gitstore.ErrHostileEnvironment):
		return "unset inherited GIT_* override environment variables before running git forge"
	case errors.Is(err, github.ErrSaturatedTimestamp):
		return "an updated_at bucket hit pagination limits with no safe advance; retry later or narrow scope"
	case errors.Is(err, github.ErrFeatureDisabled):
		return "re-enable the GitHub feature or verify records were legitimately deleted/transferred before retrying"
	case errors.Is(err, github.ErrFeatureFlagsChanged):
		return "repository features changed mid-run; re-run sync so the transition is handled cleanly"
	case errors.Is(err, archive.ErrUnsupportedVersion):
		return "upgrade git-forge to a version supporting this archive format_version"
	default:
		return ""
	}
}

func emitCLIError(stderr io.Writer, cmd string, err error, tok, accessClass string) int {
	if errors.Is(err, context.Canceled) {
		var pe *gitstore.PublishError
		hasPublishOutcome := errors.As(err, &pe)
		switch {
		case cmd == "archive" || cmd == "sync" || cmd == "snapshot import":
			switch {
			case hasPublishOutcome && pe.Committed:
				fmt.Fprintf(stderr, "%s canceled; archive ref was updated to %s\n", cmd, pe.TipOID)
			case hasPublishOutcome && !pe.VerifiedUnchanged:
				fmt.Fprintf(stderr, "%s canceled; archive ref state is unverified; run 'git forge status --all'\n", cmd)
			default:
				fmt.Fprintf(stderr, "%s canceled; the selected archive ref and checkpoints were not modified\n", cmd)
			}
		default:
			fmt.Fprintf(stderr, "%s canceled\n", cmd)
		}
		return 130
	}
	fmt.Fprintf(stderr, "%s error: %s\n", cmd, github.RedactToken(err.Error(), tok))
	if hint := actionableHint(err, accessClass); hint != "" {
		fmt.Fprintf(stderr, "hint: %s\n", hint)
	}
	return 1
}

func printSharedRepositoryReport(w io.Writer, rep *gitstore.SharedRepositoryReport, includeLimitations bool) {
	if rep == nil {
		return
	}
	tip := "absent"
	if rep.TipPresent {
		tip = rep.TipOID
	}
	fmt.Fprintf(w, "shared-repository: selected ref %s tip %s exposure=%s requires_acknowledgment=%t\n", rep.SelectedRef, tip, rep.Exposure, rep.RequiresAcknowledgment)
	if rep.RequiresAcknowledgment {
		fmt.Fprintf(w, "shared-repository: Jujutsu bookmark import/export, forget, abandon, or rewrite operations can move or remove the only archive ref; this acknowledgment covers only this operation and %s and is never persisted.\n", rep.SelectedRef)
	}
	for _, marker := range rep.Markers {
		fmt.Fprintf(w, "shared-repository [%s]: %s (%s)\n", marker.Kind, marker.Path, marker.Detail)
	}
	for _, peer := range rep.CachedPeers {
		fmt.Fprintf(w, "shared-repository peer: %s (%s)\n", peer.Ref, peer.OID)
	}
	for _, uncertainty := range rep.Uncertainty {
		fmt.Fprintf(w, "shared-repository uncertainty: %s\n", uncertainty)
	}
	if includeLimitations {
		for _, limitation := range rep.Limitations {
			fmt.Fprintf(w, "shared-repository limitation: %s\n", limitation)
		}
	}
}

func checkSharedRepositoryCLI(ctx context.Context, st *gitstore.Store, ackRef string, stderr io.Writer) (*gitstore.SharedRepositoryReport, error) {
	rep, err := st.CheckSharedRepository(ctx, st.ArchiveRef(), "", ackRef)
	if rep != nil && (rep.RequiresAcknowledgment || len(rep.Markers) > 0 || ackRef != "") {
		printSharedRepositoryReport(stderr, rep, ackRef != "" || rep.RequiresAcknowledgment)
	}
	return rep, err
}

func printDisclosureWarning(stderr io.Writer, st *gitstore.Store, ctx context.Context) {
	fmt.Fprintf(stderr, "disclosure: first write creates local orphan branch %s (no Git network writes performed).\n", st.ArchiveRef())
	fmt.Fprintln(stderr, "disclosure: future broad pushes (git push --all, git push --mirror, wildcards) or backups may expose full archive history including prior edits and embedded secrets.")
	for _, r := range st.InspectPushRisks(ctx) {
		fmt.Fprintf(stderr, "push-risk [%s]: %s\n", r.Kind, r.Message)
	}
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

func archiveNameFlag(fs *flag.FlagSet) *string {
	var name string
	fs.Func("archive-name", "Select the forge-history-<name> branch", func(value string) error {
		if value == "" {
			return errors.New("archive name must not be empty")
		}
		name = value
		return nil
	})
	return &name
}

func cmdArchive(args []string, cfg cliConfig, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("archive", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoDir := fs.String("repo-dir", ".", "Source Git repository directory")
	archiveName := archiveNameFlag(fs)
	remote := fs.String("remote", "", "Git remote name pointing to GitHub.com")
	repo := fs.String("repo", "", "Explicit GitHub owner/repo slug (mutually exclusive with --remote)")
	allowMismatch := fs.Bool("allow-source-mismatch", false, "Allow --repo to differ from origin remote")
	ack := fs.Bool("acknowledge-disclosure", false, "Acknowledge that creating the archive branch may expose archived content on future broad pushes")
	sharedAck := fs.String("acknowledge-shared-repo-risk", "", "Acknowledge shared Jujutsu repository risk for this exact selected ref and operation")
	overlapSec := fs.Int("overlap-seconds", github.DefaultOverlapSeconds, "Incremental overlap window recorded in manifest")
	tokenFile := fs.String("token-file", "", "Optional path to file containing a read-only GitHub token")
	quiet := fs.Bool("quiet", false, "Suppress progress messages")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if done, code := parseCommandFlags(fs, args, "archive", stdout, stderr); done {
		return code
	}
	if rejectExtraArgs("archive", fs.Args(), stderr) {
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

	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{ArchiveName: *archiveName})
	if err != nil {
		return emitCLIError(stderr, "archive", err, "", "")
	}
	if err := st.CheckBranchOwnership(ctx); err != nil {
		return emitCLIError(stderr, "archive", err, "", "")
	}
	existingRef, existingOID, err := st.SelectArchiveRef(ctx, "")
	if err != nil {
		return emitCLIError(stderr, "archive", err, "", "")
	}
	if existingOID != "" {
		fmt.Fprintf(stderr, "archive error: archive already exists at %s (%s); use sync with the same archive selection\n", existingRef, existingOID)
		return 1
	}
	sharedReport, err := checkSharedRepositoryCLI(ctx, st, *sharedAck, stderr)
	if err != nil {
		return emitCLIError(stderr, "archive", err, "", "")
	}
	printDisclosureWarning(stderr, st, ctx)
	if !*ack {
		return emitCLIError(stderr, "archive", gitstore.ErrDisclosureNotAcknowledged, "", "")
	}

	src, err := github.ResolveSource(ctx, st, github.SourceOptions{
		Remote:              *remote,
		Repo:                *repo,
		AllowSourceMismatch: *allowMismatch,
	}, nil)
	if err != nil {
		return emitCLIError(stderr, "archive", err, "", "")
	}
	tok, tokSrc, err := github.ResolveToken(*tokenFile, os.Getenv)
	if err != nil {
		return emitCLIError(stderr, "archive", err, "", "")
	}
	if !*quiet && !*asJSON {
		fmt.Fprintf(stderr, "Archiving GitHub %s into %s (ref %s, auth=%s)\n", src.Slug, st.CommonDir, st.ArchiveRef(), tokSrc)
	}

	client, err := github.NewClient(github.ClientOptions{
		BaseURL:    cfg.apiBaseURL,
		Token:      tok,
		UserAgent:  "hypomnema/" + version,
		HTTPClient: cfg.httpClient,
		Progress:   newProgressReporter(stderr, !*quiet && !*asJSON),
	})
	if err != nil {
		return emitCLIError(stderr, "archive", err, tok, "")
	}

	res, err := github.CollectBaseline(ctx, client, github.RunOptions{
		RepoSlug:          src.Slug,
		ProducerVersion:   version,
		OverlapSeconds:    *overlapSec,
		OverlapSecondsSet: overlapSet,
	})
	if err != nil {
		return emitCLIError(stderr, "archive", err, tok, client.AccessClass())
	}

	if !*quiet && !*asJSON {
		fmt.Fprintf(stderr, "[gitstore] publish: writing archive snapshot to %s\n", st.ArchiveRef())
	}
	empty := ""
	pub, err := st.Publish(ctx, res.Snapshot, gitstore.PublishOptions{
		AcknowledgeDisclosure:          true,
		ExpectedParentOID:              &empty,
		ExpectedSharedRepositoryState:  sharedReport.State,
		AcknowledgeSharedRepositoryRef: *sharedAck,
	})
	if err != nil {
		return emitCLIError(stderr, "archive", err, tok, client.AccessClass())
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
	archiveName := archiveNameFlag(fs)
	remote := fs.String("remote", "", "Git remote name pointing to GitHub.com")
	repo := fs.String("repo", "", "Explicit GitHub owner/repo slug (mutually exclusive with --remote)")
	allowMismatch := fs.Bool("allow-source-mismatch", false, "Allow --repo to differ from origin remote")
	allowOwnerChange := fs.Bool("allow-owner-change", false, "Explicitly authorize origin owner_id or visibility changes")
	sharedAck := fs.String("acknowledge-shared-repo-risk", "", "Acknowledge shared Jujutsu repository risk for this exact selected ref and operation")
	overlapSec := fs.Int("overlap-seconds", github.DefaultOverlapSeconds, "Incremental overlap window in seconds")
	tokenFile := fs.String("token-file", "", "Optional path to file containing a read-only GitHub token")
	quiet := fs.Bool("quiet", false, "Suppress progress messages")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if done, code := parseCommandFlags(fs, args, "sync", stdout, stderr); done {
		return code
	}
	if rejectExtraArgs("sync", fs.Args(), stderr) {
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

	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{ArchiveName: *archiveName})
	if err != nil {
		return emitCLIError(stderr, "sync", err, "", "")
	}
	if err := st.CheckBranchOwnership(ctx); err != nil {
		return emitCLIError(stderr, "sync", err, "", "")
	}
	_, baseOID, prevSnap, err := st.LoadSnapshot(ctx, "")
	if err != nil {
		return emitCLIError(stderr, "sync", err, "", "")
	}
	if baseOID == "" || prevSnap == nil {
		nameArg := ""
		if *archiveName != "" {
			nameArg = " --archive-name " + *archiveName
		}
		fmt.Fprintf(stderr, "sync error: archive not initialized at %s; run 'git forge archive --acknowledge-disclosure%s' with the same source selection first\n", st.ArchiveRef(), nameArg)
		return 1
	}

	// Fail fast on remote-tracking divergence or staleness before spending API quota.
	status, err := st.Status(ctx, "")
	if err != nil {
		return emitCLIError(stderr, "sync", err, "", prevSnap.Manifest.Access.Class)
	}
	switch status.SyncState {
	case "local_behind":
		return emitCLIError(stderr, "sync", gitstore.ErrLocalBehindRemote, "", prevSnap.Manifest.Access.Class)
	case "diverged", "remotes_diverged":
		return emitCLIError(stderr, "sync", gitstore.ErrDivergedHistory, "", prevSnap.Manifest.Access.Class)
	}
	sharedReport, err := checkSharedRepositoryCLI(ctx, st, *sharedAck, stderr)
	if err != nil {
		return emitCLIError(stderr, "sync", err, "", prevSnap.Manifest.Access.Class)
	}

	src, err := github.ResolveSource(ctx, st, github.SourceOptions{
		Remote:              *remote,
		Repo:                *repo,
		AllowSourceMismatch: *allowMismatch,
	}, &prevSnap.Manifest.Origin)
	if err != nil {
		return emitCLIError(stderr, "sync", err, "", prevSnap.Manifest.Access.Class)
	}
	tok, tokSrc, err := github.ResolveToken(*tokenFile, os.Getenv)
	if err != nil {
		return emitCLIError(stderr, "sync", err, "", prevSnap.Manifest.Access.Class)
	}
	modeLabel := "incremental"
	if *full {
		modeLabel = "full"
	}
	if !*quiet && !*asJSON {
		fmt.Fprintf(stderr, "Syncing (%s) GitHub %s into %s (ref %s, base %s, auth=%s)\n", modeLabel, src.Slug, st.CommonDir, st.ArchiveRef(), shortOID(baseOID), tokSrc)
	}

	client, err := github.NewClient(github.ClientOptions{
		BaseURL:    cfg.apiBaseURL,
		Token:      tok,
		UserAgent:  "hypomnema/" + version,
		HTTPClient: cfg.httpClient,
		Progress:   newProgressReporter(stderr, !*quiet && !*asJSON),
	})
	if err != nil {
		return emitCLIError(stderr, "sync", err, tok, "")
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
		return emitCLIError(stderr, "sync", err, tok, client.AccessClass())
	}

	if !*quiet && !*asJSON {
		fmt.Fprintf(stderr, "[gitstore] publish: writing archive snapshot to %s\n", st.ArchiveRef())
	}
	pub, err := st.Publish(ctx, res.Snapshot, gitstore.PublishOptions{
		AllowOwnerOrVisibilityChange:   *allowOwnerChange,
		ExpectedParentOID:              &baseOID,
		ExpectedSharedRepositoryState:  sharedReport.State,
		AcknowledgeSharedRepositoryRef: *sharedAck,
	})
	if err != nil {
		return emitCLIError(stderr, "sync", err, tok, client.AccessClass())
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
		fmt.Fprintf(stdout, "No changes; %s remains at %s (requests=%d)\n", s.Publish.Ref, s.Publish.TipOID, s.Stats.TotalRequests)
	} else {
		fmt.Fprintf(stdout, "Published %s to %s (tree %s, requests=%d, subtrees reused=%d, created=%d)\n",
			s.Publish.TipOID, s.Publish.Ref, s.Publish.TreeOID, s.Stats.TotalRequests, s.Publish.SubtreesReused, s.Publish.SubtreesCreated)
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
	if s.Publish.Initialized {
		fmt.Fprintf(stderr, "disclosure: created local orphan branch %s (no Git network writes performed). Future broad pushes or mirrors may publish this history.\n", s.Publish.Ref)
	}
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
	all := fs.Bool("all", false, "List local and cached tracking archive refs")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if done, code := parseCommandFlags(fs, args, "status", stdout, stderr); done {
		return code
	}
	if rejectExtraArgs("status", fs.Args(), stderr) {
		return 2
	}

	if *all && *ref != "" {
		fmt.Fprintln(stderr, "status: --all and --ref are mutually exclusive")
		return 2
	}

	ctx, stop := signalContext()
	defer stop()
	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{})
	if err != nil {
		return emitCLIError(stderr, "status", err, "", "")
	}
	if *all {
		inventory, err := st.StatusAll(ctx)
		if err != nil {
			return emitCLIError(stderr, "status", err, "", "")
		}
		if *asJSON {
			if err := writeJSON(stdout, inventory); err != nil {
				return emitCLIError(stderr, "status", err, "", "")
			}
		} else {
			printArchiveInventory(stdout, inventory)
		}
		return 0
	}
	rep, err := st.Status(ctx, *ref)
	if err != nil {
		return emitCLIError(stderr, "status", err, "", "")
	}
	if *asJSON {
		if err := writeJSON(stdout, rep); err != nil {
			fmt.Fprintf(stderr, "status error: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprintln(stdout, "Archive / Identity:")
	fmt.Fprintf(stdout, "  Repository: %s\n", rep.RepoDir)
	fmt.Fprintf(stdout, "  Common dir: %s\n", rep.CommonDir)
	fmt.Fprintf(stdout, "  Target ref: %s\n", rep.TargetRef)
	fmt.Fprintf(stdout, "  Sync state: %s\n", rep.SyncState)
	if rep.LocalTip != "" {
		fmt.Fprintf(stdout, "  Local tip:  %s\n", rep.LocalTip)
	}
	for _, rc := range rep.RemoteArchives {
		fmt.Fprintf(stdout, "  Cached tracking ref: %s (%s)\n", rc.Ref, rc.OID)
	}
	if rep.Origin != nil {
		fmt.Fprintf(stdout, "  Origin:     %s/%s %s (repo_id=%s, owner_id=%s, visibility=%s)\n",
			rep.Origin.Provider, rep.Origin.Instance, rep.Origin.Slug,
			rep.Origin.RepositoryID, rep.Origin.OwnerID, rep.Origin.Visibility)
		if len(rep.Origin.Aliases) > 0 {
			fmt.Fprintf(stdout, "  Aliases:    %s\n", strings.Join(rep.Origin.Aliases, ", "))
		}
		fmt.Fprintf(stdout, "  Format:     v%d\n", rep.FormatVersion)
	}
	if rep.APIVersion != "" {
		fmt.Fprintf(stdout, "  API ver:    %s\n", rep.APIVersion)
	}
	if rep.Access != nil {
		fmt.Fprintf(stdout, "  Access:     %s (has_issues=%t, has_pull_requests=%t)\n",
			rep.Access.Class, rep.Access.Features.HasIssues, rep.Access.Features.HasPullRequests)
	}
	for _, warning := range rep.Warnings {
		fmt.Fprintf(stdout, "  Warning: %q\n", warning)
	}
	if *ref == "" {
		switch rep.SyncState {
		case "uninitialized":
			fmt.Fprintln(stdout, "  Next step:  run 'git forge archive --acknowledge-disclosure' to create the initial baseline")
		case "remote_only":
			fmt.Fprintln(stdout, "  Next step:  archive discovered offline on remote-tracking ref; 'git forge sync' continues it without a second root")
		case "local_behind":
			fmt.Fprintln(stdout, "  Next step:  fast-forward refs/heads/forge-history from the reviewed remote before syncing")
		case "diverged", "remotes_diverged":
			fmt.Fprintln(stdout, "  Next step:  resolve diverged forge-history tips manually before syncing")
		}

	}

	if rep.SharedRepository != nil {
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "Shared Jujutsu Repository Risk:")
		printSharedRepositoryReport(stdout, rep.SharedRepository, true)
	}

	if rep.Run != nil || len(rep.Coverage) > 0 {
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "Freshness & Coverage (distinct from integrity):")
		if rep.Run != nil {
			fmt.Fprintf(stdout, "  Latest run: %s (%s to %s, overlap=%ds)\n",
				rep.Run.Mode, rep.Run.Start, rep.Run.End, rep.Run.OverlapSeconds)
		}
		if oldest := oldestNonExcludedLastFull(rep.Coverage); oldest != "" {
			fmt.Fprintf(stdout, "  Oldest full: %s\n", oldest)
		}
		for _, fam := range archive.RequiredCoverageFamilies {
			cov, ok := rep.Coverage[fam]
			if !ok {
				continue
			}
			fmt.Fprintln(stdout, formatCoverageLine(fam, cov))
		}
		if needsFullFreshnessHint(rep.Coverage) {
			fmt.Fprintln(stdout, "  Freshness:  incremental coverage present; run a full sync with the archive and source selections for this history")
		}
		fmt.Fprintln(stdout, "  Offline:    local and remote-tracking refs cannot verify remote freshness without syncing")
	}

	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "Uncertainty / Unconfirmed Records:")
	if reasons := formatReasonCounts(rep.UnconfirmedByReason); reasons != "" {
		fmt.Fprintf(stdout, "  Unconfirmed: %d (%s; prior bytes retained)\n", len(rep.Unconfirmed), reasons)
	} else {
		fmt.Fprintf(stdout, "  Unconfirmed: %d\n", len(rep.Unconfirmed))
	}
	for _, u := range rep.Unconfirmed {
		fmt.Fprintf(stdout, "    - %s (%s since %s): %s\n", u.Path, u.Reason, u.Since, u.Evidence)
	}

	if len(rep.ExcludedFamilies) > 0 || len(rep.Limitations) > 0 {
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "Known Exclusions & Limitations:")
		if excl := formatExcludedFamilies(rep.ExcludedFamilies); excl != "" {
			fmt.Fprintf(stdout, "  Excluded:    %s\n", excl)
		}
		for _, lim := range rep.Limitations {
			if desc, ok := limitationDescriptions[lim]; ok {
				fmt.Fprintf(stdout, "  - %s: %s\n", lim, desc)
			} else {
				fmt.Fprintf(stdout, "  - %s\n", lim)
			}
		}
	}

	if len(rep.ActiveHooks) > 0 || len(rep.PushRisks) > 0 {
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "Hooks & Publication-Risk Diagnostics:")
		if len(rep.ActiveHooks) > 0 {
			fmt.Fprintf(stdout, "  Active reference-transaction hooks: %d\n", len(rep.ActiveHooks))
			for _, h := range rep.ActiveHooks {
				fmt.Fprintf(stdout, "    - %s\n", h)
			}
		}
		if len(rep.PushRisks) > 0 {
			fmt.Fprintln(stdout, "  Push-risk warnings:")
			for _, r := range rep.PushRisks {
				fmt.Fprintf(stdout, "    - [%s] %s\n", r.Kind, r.Message)
			}
		}
	}
	return 0
}

func printArchiveInventory(w io.Writer, inventory *gitstore.ArchiveInventory) {
	fmt.Fprintln(w, "Offline archive inventory. Tracking refs are cached. Live remote freshness is unknown.")
	if len(inventory.Archives) == 0 {
		fmt.Fprintln(w, "No archive refs found.")
	}
	for _, entry := range inventory.Archives {
		fmt.Fprintf(w, "\n%s %s (%s)\n", entry.Ref, entry.OID, entry.SyncState)
		if entry.Origin != nil {
			fmt.Fprintf(w, "  Origin: %s/%s %s (repo_id=%s, visibility=%s)\n",
				entry.Origin.Provider, entry.Origin.Instance, entry.Origin.Slug,
				entry.Origin.RepositoryID, entry.Origin.Visibility)
			fmt.Fprintf(w, "  Latest run: %s (%s to %s)\n", entry.Run.Mode, entry.Run.Start, entry.Run.End)
			for _, family := range archive.RequiredCoverageFamilies {
				if coverage, ok := entry.Coverage[family]; ok {
					fmt.Fprintln(w, formatCoverageLine(family, coverage))
				}
			}
		}
		for _, warning := range entry.Warnings {
			fmt.Fprintf(w, "  Warning: %q\n", warning)
		}
		if entry.SharedRepository != nil {
			printSharedRepositoryReport(w, entry.SharedRepository, false)
		}
	}
}

func cmdVerify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoDir := fs.String("repo-dir", ".", "Source Git repository directory")
	ref := fs.String("ref", "", "Optional explicit archive ref to verify")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if done, code := parseCommandFlags(fs, args, "verify", stdout, stderr); done {
		return code
	}
	if rejectExtraArgs("verify", fs.Args(), stderr) {
		return 2
	}

	ctx, stop := signalContext()
	defer stop()
	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{})
	if err != nil {
		return emitCLIError(stderr, "verify", err, "", "")
	}
	rep, _ := st.Verify(ctx, *ref)
	if errors.Is(ctx.Err(), context.Canceled) {
		return emitCLIError(stderr, "verify", ctx.Err(), "", "")
	}
	if *asJSON {
		if err := writeJSON(stdout, rep); err != nil {
			fmt.Fprintf(stderr, "verify error: %v\n", err)
			return 1
		}
		if !rep.IntegrityOK && rep.SyncState != "remotes_diverged" {
			return 1
		}
		return 0
	}

	state := "FAIL"
	switch {
	case rep.IntegrityOK:
		state = "PASS"
	case rep.SyncState == "remotes_diverged":
		state = "NOT CHECKED"
	}
	fmt.Fprintf(stdout, "Integrity: %s\n", state)
	fmt.Fprintf(stdout, "Ref:       %s\n", rep.Ref)
	if rep.SyncState != "" {
		fmt.Fprintf(stdout, "Sync state: %s\n", rep.SyncState)
	}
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
	fmt.Fprintln(stdout, "Freshness & Coverage (distinct from integrity):")
	if rep.Run != nil {
		fmt.Fprintf(stdout, "  Latest run:  %s (%s to %s, overlap=%ds)\n",
			rep.Run.Mode, rep.Run.Start, rep.Run.End, rep.Run.OverlapSeconds)
	} else if rep.RunMode != "" {
		fmt.Fprintf(stdout, "  Run mode:    %s\n", rep.RunMode)
	}
	if oldest := oldestNonExcludedLastFull(rep.Coverage); oldest != "" {
		fmt.Fprintf(stdout, "  Oldest full: %s\n", oldest)
	}
	for _, fam := range archive.RequiredCoverageFamilies {
		cov, ok := rep.Coverage[fam]
		if !ok {
			continue
		}
		fmt.Fprintln(stdout, formatCoverageLine(fam, cov))
	}
	if needsFullFreshnessHint(rep.Coverage) {
		fmt.Fprintln(stdout, "  Freshness:   incremental coverage present; run a full sync with the archive and source selections for this history")
	}
	fmt.Fprintln(stdout, "  Offline:     local and remote-tracking refs cannot verify remote freshness without syncing")

	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "Uncertainty:")
	if reasons := formatReasonCounts(rep.UnconfirmedByReason); reasons != "" {
		fmt.Fprintf(stdout, "  Unconfirmed: %d (%s; prior bytes retained)\n", rep.UnconfirmedCount, reasons)
	} else {
		fmt.Fprintf(stdout, "  Unconfirmed: %d\n", rep.UnconfirmedCount)
	}

	if len(rep.ExcludedFamilies) > 0 || len(rep.Limitations) > 0 {
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "Known Exclusions & Limitations:")
		if excl := formatExcludedFamilies(rep.ExcludedFamilies); excl != "" {
			fmt.Fprintf(stdout, "  Excluded:    %s\n", excl)
		}
		for _, lim := range rep.Limitations {
			if desc, ok := limitationDescriptions[lim]; ok {
				fmt.Fprintf(stdout, "  - %s: %s\n", lim, desc)
			} else {
				fmt.Fprintf(stdout, "  - %s\n", lim)
			}
		}
	}
	if !rep.IntegrityOK && rep.SyncState != "remotes_diverged" {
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
	if done, code := parseCommandFlags(fs, reorderReadArgs(args), "inspect", stdout, stderr); done {
		return code
	}
	pos := fs.Args()
	sub := "list"
	if len(pos) > 0 {
		sub = pos[0]
	}

	ctx, stop := signalContext()
	defer stop()
	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{})
	if err != nil {
		return emitCLIError(stderr, "inspect", err, "", "")
	}

	switch sub {
	case "list":
		if len(pos) > 1 {
			fmt.Fprintf(stderr, "inspect list: unexpected argument %q\n", pos[1])
			return 2
		}
		items, err := st.ListItems(ctx, *ref)
		if err != nil {
			return emitCLIError(stderr, "inspect", err, "", "")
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
	if len(args) == 0 {
		_ = printCommandHelp(stderr, "snapshot")
		return 2
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_ = printCommandHelp(stdout, "snapshot")
		return 0
	}
	if args[0] != "import" {
		_ = printCommandHelp(stderr, "snapshot")
		return 2
	}
	fs := flag.NewFlagSet("snapshot import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fromDir := fs.String("from", "", "Path to canonical JSON snapshot fixture directory")
	repoDir := fs.String("repo-dir", ".", "Source Git repository directory")
	archiveName := archiveNameFlag(fs)
	ack := fs.Bool("acknowledge-disclosure", false, "Acknowledge that creating forge-history may expose archived content on future broad pushes")
	sharedAck := fs.String("acknowledge-shared-repo-risk", "", "Acknowledge shared Jujutsu repository risk for this exact selected ref and operation")
	allowChange := fs.Bool("allow-owner-change", false, "Explicitly authorize origin owner_id or visibility changes")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if done, code := parseCommandFlags(fs, args[1:], "snapshot", stdout, stderr); done {
		return code
	}
	if rejectExtraArgs("snapshot import", fs.Args(), stderr) {
		return 2
	}
	if *fromDir == "" {
		fmt.Fprintln(stderr, "snapshot import: --from <dir> is required")
		return 2
	}

	snap, err := archive.LoadFixtureDir(*fromDir)
	if err != nil {
		return emitCLIError(stderr, "snapshot import", err, "", "")
	}

	ctx, stop := signalContext()
	defer stop()
	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{ArchiveName: *archiveName})
	if err != nil {
		return emitCLIError(stderr, "snapshot import", err, "", "")
	}
	existingRef, baseOID, selErr := st.SelectArchiveRef(ctx, "")
	if selErr != nil {
		return emitCLIError(stderr, "snapshot import", selErr, "", "")
	}
	if baseOID == "" && existingRef == st.ArchiveRef() {
		printDisclosureWarning(stderr, st, ctx)
	}
	sharedReport, err := checkSharedRepositoryCLI(ctx, st, *sharedAck, stderr)
	if err != nil {
		return emitCLIError(stderr, "snapshot import", err, "", "")
	}
	res, err := st.Publish(ctx, snap, gitstore.PublishOptions{
		AcknowledgeDisclosure:          *ack,
		AllowOwnerOrVisibilityChange:   *allowChange,
		ExpectedParentOID:              &baseOID,
		ExpectedSharedRepositoryState:  sharedReport.State,
		AcknowledgeSharedRepositoryRef: *sharedAck,
	})
	if err != nil {
		return emitCLIError(stderr, "snapshot import", err, "", "")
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
	if res.Initialized {
		fmt.Fprintf(stderr, "disclosure: created local orphan branch %s (no Git network writes performed). Future broad pushes or mirrors may publish this history.\n", st.ArchiveRef())
	}
	if res.SeededFromRemote != "" {
		fmt.Fprintf(stdout, "Continued from remote-tracking ref %s\n", res.SeededFromRemote)
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}
	return 0
}
