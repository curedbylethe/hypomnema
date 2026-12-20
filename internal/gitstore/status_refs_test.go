package gitstore

import (
	"context"
	"errors"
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
	const symbolic = "refs/remotes/backup/forge-history-new"
	runGitTest(t, dir, env, "symbolic-ref", symbolic, local)
	if _, err := s.Status(ctx, symbolic); !errors.Is(err, ErrSymbolicRef) {
		t.Fatalf("symbolic selection: %v", err)
	}
	const independent = "refs/remotes/backup/forge-history-other"
	runGitTest(t, dir, env, "update-ref", independent, tip.TipOID)
	before := runGitTest(t, dir, env, "show-ref")
	if rep := assertStatus(local, "unknown", old.TipOID, 0); len(rep.Warnings) != 2 {
		t.Fatalf("expected warnings for both invalid peers, got %v", rep.Warnings)
	}
	all, err := s.StatusAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if all.RemoteFreshness != "unknown" || len(all.Archives) != 6 {
		t.Fatalf("inventory freshness or ref count: %s, %d", all.RemoteFreshness, len(all.Archives))
	}
	for _, entry := range all.Archives {
		switch entry.Ref {
		case independent:
			if entry.SyncState != "remote_only" || entry.OID != tip.TipOID ||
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
	if after := runGitTest(t, dir, env, "show-ref"); after != before {
		t.Fatalf("offline status changed refs: before=%q after=%q", before, after)
	}
}
