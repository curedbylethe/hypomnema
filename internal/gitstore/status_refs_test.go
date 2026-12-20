package gitstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

func TestStatusScopesExplicitArchive(t *testing.T) {
	ctx := context.Background()
	dir, env := initSourceRepo(t)
	s, err := Open(ctx, dir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	first := loadFixture(t, "v1_baseline")
	old, err := s.Publish(ctx, first, PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}

	otherDir, otherEnv := initSourceRepo(t)
	other, err := Open(ctx, otherDir, OpenOptions{Env: otherEnv})
	if err != nil {
		t.Fatal(err)
	}
	second := loadFixture(t, "v1_baseline")
	second.Manifest.Origin.RepositoryID = "2234567890123456789"
	second.Manifest.Origin.Visibility = "private"
	root, err := other.Publish(ctx, second, PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}
	second.Manifest.Run.End = "2026-12-18T10:06:00Z"
	tip, err := other.Publish(ctx, second, PublishOptions{})
	if err != nil || tip.TipOID == root.TipOID {
		t.Fatalf("advance second archive: %+v, %v", tip, err)
	}

	const tracking = "refs/remotes/origin/forge-history-new"
	const local = "refs/heads/forge-history-new"
	runGitTest(t, dir, env, "fetch", "--no-tags", otherDir, archive.ArchiveRef+":"+tracking)
	runGitTest(t, dir, env, "remote", "add", "origin", "https://example.invalid/acme/widget")
	runGitTest(t, dir, env, "update-ref", "refs/remotes/origin/forge-history", old.TipOID)
	assertStatus := func(ref, state, localOID string, remotes int) *StatusReport {
		t.Helper()
		report, err := s.Status(ctx, ref)
		if err != nil || report.TargetRef != ref || report.SyncState != state ||
			report.LocalTip != localOID || report.HasLocal != (localOID != "") || len(report.RemoteArchives) != remotes {
			t.Fatalf("status %s: %+v, %v", ref, report, err)
		}
		return report
	}
	rep := assertStatus(tracking, "remote_only", "", 1)
	if rep.Origin.RepositoryID != second.Manifest.Origin.RepositoryID || rep.RemoteArchives[0].Ref != tracking ||
		rep.RemoteArchives[0].OID != tip.TipOID || len(rep.PushRisks) != 0 {
		t.Fatalf("status borrowed unrelated ref or origin: %+v", rep)
	}

	runGitTest(t, dir, env, "update-ref", local, root.TipOID)
	assertStatus(local, "local_behind", root.TipOID, 1)
	assertStatus(tracking, "local_behind", root.TipOID, 1)

	tree := runGitTest(t, dir, env, "rev-parse", tip.TipOID+"^{tree}")
	fork := runGitTest(t, dir, env, "commit-tree", tree, "-p", root.TipOID, "-m", "divergent snapshot")
	runGitTest(t, dir, env, "update-ref", local, fork)
	assertStatus(tracking, "diverged", fork, 1)

	// A namesake tracking ref with a reused slug must not supply a local tip.
	runGitTest(t, dir, env, "update-ref", local, old.TipOID)
	assertStatus(tracking, "remote_only", "", 1)
	assertStatus(local, "local_only", old.TipOID, 0)
	runGitTest(t, dir, env, "update-ref", "-d", tracking)
	assertStatus(local, "local_only", old.TipOID, 0)

	_, err = s.Status(ctx, tracking)
	if !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("missing selection: %v", err)
	}
	runGitTest(t, dir, env, "update-ref", tracking, "HEAD")
	_, err = s.Status(ctx, tracking)
	if !errors.Is(err, ErrInvalidArchive) || !strings.Contains(err.Error(), tracking) {
		t.Fatalf("malformed selection: %v", err)
	}
	runGitTest(t, dir, env, "remote", "add", "team/backup", "https://example.invalid/backup")
	const symbolic = "refs/remotes/team/backup/forge-history-new"
	const absent = "refs/heads/absent"
	runGitTest(t, dir, env, "symbolic-ref", symbolic, absent)
	if _, err := s.Status(ctx, symbolic); !errors.Is(err, ErrSymbolicRef) {
		t.Fatalf("symbolic selection: %v", err)
	}
	const independent = "refs/remotes/team/backup/forge-history-other"
	runGitTest(t, dir, env, "update-ref", independent, tip.TipOID)
	runGitTest(t, dir, env, "update-ref", "refs/heads/forge-history-other", root.TipOID)
	assertStatus(independent, "local_behind", root.TipOID, 1)

	const nestedDefault = "refs/remotes/team/backup/forge-history"
	runGitTest(t, dir, env, "update-ref", nestedDefault, old.TipOID)
	defaultStatus, err := s.Status(ctx, "")
	if err != nil || len(defaultStatus.RemoteArchives) != 2 || defaultStatus.RemoteArchives[1].Ref != nestedDefault {
		t.Fatalf("default status missed nested tracking ref: %+v, %v", defaultStatus, err)
	}
	runGitTest(t, dir, env, "update-ref", "-d", nestedDefault)

	before := runGitTest(t, dir, env, "show-ref")
	if rep := assertStatus(local, "unknown", old.TipOID, 0); len(rep.Warnings) != 2 {
		t.Fatalf("expected warnings for both invalid peers, got %v", rep.Warnings)
	}
	all, err := s.StatusAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if all.RemoteFreshness != "unknown" || len(all.Archives) != 7 {
		t.Fatalf("inventory freshness or ref count: %s, %d", all.RemoteFreshness, len(all.Archives))
	}
	for _, entry := range all.Archives {
		switch entry.Ref {
		case independent:
			if entry.SyncState != "local_behind" || entry.OID != tip.TipOID || entry.LocalTip != root.TipOID ||
				entry.Origin.RepositoryID != second.Manifest.Origin.RepositoryID ||
				entry.Origin.Visibility != "private" || entry.Run.End != second.Manifest.Run.End ||
				entry.Coverage["issues"].Mode != "full" {
				t.Fatalf("independent archive metadata: %+v", entry)
			}
		case local:
			if entry.SyncState != "unknown" || len(entry.Warnings) != 2+len(first.Manifest.Limitations) ||
				len(entry.RemoteArchives) != 0 {
				t.Fatalf("incomplete archive topology: %+v", entry)
			}
		case tracking, symbolic:
			if entry.SyncState != "invalid" || len(entry.Warnings) == 0 || entry.Origin != nil {
				t.Fatalf("malformed archive was trusted: %+v", entry)
			}
		}
	}
	if target := runGitTest(t, dir, env, "symbolic-ref", symbolic); target != absent {
		t.Fatalf("symbolic ref changed to %q", target)
	}
	if after := runGitTest(t, dir, env, "show-ref"); after != before {
		t.Fatalf("offline status changed refs: before=%q after=%q", before, after)
	}

	runGitTest(t, dir, env, "symbolic-ref", absent, symbolic)
	assertStatus(local, "unknown", old.TipOID, 0)
	all, err = s.StatusAll(ctx)
	if err != nil {
		t.Fatalf("inventory with a symbolic cycle: %v", err)
	}
	for _, entry := range all.Archives {
		if entry.Ref == symbolic {
			if entry.SyncState != "invalid" || len(entry.Warnings) == 0 {
				t.Fatalf("symbolic cycle was trusted: %+v", entry)
			}
			return
		}
	}
	t.Fatalf("inventory omitted symbolic cycle at %s", symbolic)
}

func TestStatusRejectsIncompleteManifest(t *testing.T) {
	ctx := context.Background()
	dir, env := initSourceRepo(t)
	s, err := Open(ctx, dir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	fixture := loadFixture(t, "v1_baseline")
	fixture.Manifest.Coverage = map[string]archive.FamilyCoverage{}
	raw, err := json.Marshal(fixture.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := s.run(ctx, nil, bytes.NewReader(raw), "hash-object", "-w", "--stdin")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := s.run(ctx, nil, strings.NewReader(fmt.Sprintf("100644 blob %s\tmanifest.json\n", bytes.TrimSpace(blob))), "mktree")
	if err != nil {
		t.Fatal(err)
	}
	tip := runGitTest(t, dir, env, "commit-tree", strings.TrimSpace(string(tree)), "-m", "incomplete manifest")
	runGitTest(t, dir, env, "update-ref", archive.ArchiveRef, tip)
	for _, ref := range []string{"", archive.ArchiveRef} {
		if _, err := s.Status(ctx, ref); err == nil ||
			!strings.Contains(err.Error(), "manifest.coverage missing required family") {
			t.Fatalf("incomplete coverage selection %q: %v", ref, err)
		}
	}
	inventory, err := s.StatusAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Archives) != 1 || inventory.Archives[0].SyncState != "invalid" ||
		len(inventory.Archives[0].Warnings) == 0 {
		t.Fatalf("incomplete coverage inventory: %+v", inventory)
	}
}

func TestOfflineSelectionRejectsSymbolicCycles(t *testing.T) {
	ctx := context.Background()
	dir, env := initSourceRepo(t)
	s, err := Open(ctx, dir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"refs/tags/cycle", "refs/remotes/unconfigured/forge-history", "refs/heads/forge-history-mirror", archive.ArchiveRef} {
		runGitTest(t, dir, env, "symbolic-ref", ref, ref)
		if _, _, err := s.SelectArchiveRef(ctx, ref); !errors.Is(err, ErrSymbolicRef) {
			t.Errorf("select %s: %v", ref, err)
		}
	}
	if _, err := s.Status(ctx, ""); !errors.Is(err, ErrSymbolicRef) {
		t.Errorf("default status: %v", err)
	}
}

func TestStatusInventoryWithCRLF(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Git output shim uses a POSIX shell")
	}
	ctx := context.Background()
	dir, env := initSourceRepo(t)
	store, err := Open(ctx, dir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	published, err := store.Publish(ctx, loadFixture(t, "v1_baseline"), PublishOptions{AcknowledgeDisclosure: true})
	if err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, env, "remote", "add", "origin", "https://example.invalid/origin")
	runGitTest(t, dir, env, "remote", "add", "team/backup", "https://example.invalid/backup")
	tracking := "refs/remotes/team/backup/forge-history"
	runGitTest(t, dir, env, "update-ref", tracking, published.TipOID)
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(t.TempDir(), "git-wrapper")
	script := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
	if [ "$arg" = remote ] || [ "$arg" = '--format=%%(refname)%%09%%(objectname)%%09%%(symref)' ]; then
		out=$(%q "$@") || exit "$?"
		printf '%%s\n' "$out" | awk '{ printf "%%s\r\n", $0 }'
		exit "$?"
	fi
done
exec %q "$@"
`, gitBin, gitBin)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	store.GitBin = wrapper
	inventory, err := store.StatusAll(ctx)
	if err != nil || len(inventory.Archives) != 2 || inventory.Archives[1].Ref != tracking ||
		inventory.Archives[1].SyncState != "in_sync" {
		t.Fatalf("inventory with CRLF Git output: %+v, %v", inventory, err)
	}
}
