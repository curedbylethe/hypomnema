package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/curedbylethe/hypomnema/internal/archive"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

// version is overridable at build time via -ldflags "-X main.version=...".
var version = "v0.1.0-dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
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
	case "status":
		return cmdStatus(rest, stdout, stderr)
	case "verify":
		return cmdVerify(rest, stdout, stderr)
	case "inspect":
		return cmdInspect(rest, stdout, stderr)
	case "snapshot":
		return cmdSnapshot(rest, stdout, stderr)
	case "archive", "sync":
		fmt.Fprintf(stderr, "git-forge %s: live GitHub collection is planned for M2 and is not implemented in this build.\n", cmd)
		fmt.Fprintf(stderr, "Use offline commands instead: snapshot import, status, verify, inspect.\n")
		return 1
	default:
		fmt.Fprintf(stderr, "git-forge: unknown command %q\n", cmd)
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: git forge <command> [flags]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Offline commands (M0/M1):")
	fmt.Fprintln(w, "  status           Show archive binding, coverage, unconfirmed records, hooks, and push risks")
	fmt.Fprintln(w, "  verify           Verify object integrity, ancestry, schemas, records, and Markdown transcripts")
	fmt.Fprintln(w, "  inspect          Browse archived records offline (list | issue <N> | pr <N> | file <path>)")
	fmt.Fprintln(w, "  snapshot import  Validate and publish a local snapshot fixture directory into forge-history")
	fmt.Fprintln(w, "  version          Print version and archive format version")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Planned for M2:")
	fmt.Fprintln(w, "  archive          Live GitHub baseline capture (not yet implemented)")
	fmt.Fprintln(w, "  sync             Live GitHub incremental sync (not yet implemented)")
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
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
		fmt.Fprintf(stdout, "Format:     v%d\n", rep.FormatVersion)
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
			extra := ""
			if cov.LastFull != nil {
				extra += " last_full=" + *cov.LastFull
			}
			if cov.Checkpoint != nil {
				extra += " checkpoint=" + *cov.Checkpoint
			}
			if cov.ExclusionReason != nil {
				extra += " excluded=" + *cov.ExclusionReason
			}
			fmt.Fprintf(stdout, "  %-15s mode=%-16s stored=%d gaps=%d%s\n", fam, cov.Mode, cov.Stored, cov.RecoveredGaps, extra)
		}
	}
	fmt.Fprintf(stdout, "Unconfirmed: %d\n", len(rep.Unconfirmed))
	for _, u := range rep.Unconfirmed {
		fmt.Fprintf(stdout, "  - %s (%s since %s)\n", u.Path, u.Reason, u.Since)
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
		extra := ""
		if cov.ExclusionReason != nil {
			extra = " (" + *cov.ExclusionReason + ")"
		}
		fmt.Fprintf(stdout, "  %-15s mode=%-16s stored=%d%s\n", fam, cov.Mode, cov.Stored, extra)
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
