package gitstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

func historyRepo(t *testing.T) (*Store, func(...string) string) {
	t.Helper()
	dir, env := initSourceRepo(t)
	st, err := Open(t.Context(), dir, OpenOptions{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	return st, func(args ...string) string {
		t.Helper()
		return runGitTest(t, dir, env, args...)
	}
}

func historyTree(t *testing.T, st *Store, snap *archive.Snapshot) string {
	t.Helper()
	files, err := archive.RenderTree(snap)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := st.BuildTreeIncremental(t.Context(), "", files)
	if err != nil {
		t.Fatal(err)
	}
	return tree.TreeOID
}

func TestLoadSnapshotPair(t *testing.T) {
	st, git := historyRepo(t)
	if _, err := st.LoadSnapshotPair(t.Context(), "", nil); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("uninitialized archive: %v", err)
	}
	base := historyTree(t, st, loadFixture(t, "v1_baseline"))
	change := historyTree(t, st, loadFixture(t, "v1_incremental"))
	root := git("commit-tree", base, "-m", "root")
	mid := git("commit-tree", change, "-p", root, "-m", "change")
	tip := git("commit-tree", base, "-p", mid, "-m", "revert")
	const named = "refs/heads/forge-history-team"
	const tracking = "refs/remotes/origin/forge-history"
	git("update-ref", archive.ArchiveRef, root)
	git("update-ref", named, tip)
	git("update-ref", tracking, mid)

	for _, tc := range []struct {
		name, ref     string
		revs          []string
		before, after string
		trees         int
	}{
		{"root", "", nil, "", root, 1},
		{"parent", named, nil, mid, tip, 2},
		{"same", named, []string{mid, "forge-history-team^"}, mid, mid, 1},
		{"distinct commits sharing tree", named, []string{named + "~2", named}, root, tip, 1},
		{"reverse", named, []string{strings.ToUpper(mid[:12]), tip + "~2"}, mid, root, 2},
		{"tracking", tracking, []string{"origin/forge-history^", tracking}, root, mid, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := filepath.Join(t.TempDir(), "git.trace")
			reader := *st
			reader.BaseEnv = append(reader.BaseEnv, "GIT_TRACE="+trace)
			pair, err := reader.LoadSnapshotPair(t.Context(), tc.ref, tc.revs)
			if err != nil {
				t.Fatal(err)
			}
			ref := tc.ref
			if ref == "" {
				ref = archive.ArchiveRef
			}
			if pair.Ref != ref || pair.BeforeOID != tc.before || pair.AfterOID != tc.after {
				t.Fatalf("unexpected endpoints: %+v", pair)
			}
			check := func(oid string, snap *archive.Snapshot) {
				t.Helper()
				if (snap == nil) != (oid == "") || (snap != nil && (snap.Manifest.Run.Mode == "incremental") != (oid == mid)) {
					t.Fatalf("wrong snapshot at %q", oid)
				}
			}
			check(tc.before, pair.Before)
			check(tc.after, pair.After)
			calls, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			for cmd, n := range map[string]int{"rev-list ": 1, "ls-tree ": tc.trees, "cat-file --batch": tc.trees} {
				if got := strings.Count(string(calls), cmd); got != n {
					t.Errorf("expected %d %s calls, got %d\n%s", n, cmd, got, calls)
				}
			}
		})
	}

	git("update-ref", "-d", archive.ArchiveRef)
	pair, err := st.LoadSnapshotPair(t.Context(), "", nil)
	if err != nil || pair.Ref != tracking || pair.BeforeOID != root || pair.AfterOID != mid {
		t.Fatalf("tracking fallback: %+v, %v", pair, err)
	}
}

func TestLoadSnapshotPairRejectsInvalidHistory(t *testing.T) {
	st, git := historyRepo(t)
	tree := historyTree(t, st, loadFixture(t, "v1_baseline"))
	root := git("commit-tree", tree, "-m", "root")
	tip := git("commit-tree", tree, "-p", root, "-m", "tip")
	fork := git("commit-tree", tree, "-p", root, "-m", "fork")
	merge := git("commit-tree", tree, "-p", tip, "-p", fork, "-m", "merge")
	git("update-ref", archive.ArchiveRef, tip)
	git("update-ref", "refs/heads/forge-history-merge", merge)
	git("symbolic-ref", "refs/heads/alias", archive.ArchiveRef)
	git("tag", "-a", "indirect", tip, "-m", "tag")
	reject := func(ref string, revisions ...string) {
		t.Helper()
		if pair, err := st.LoadSnapshotPair(t.Context(), ref, revisions); err == nil || pair != nil {
			t.Errorf("expected failure for ref %q, revisions %q, got %+v, %v", ref, revisions, pair, err)
		}
	}
	reject("", root)
	reject("", root, root, root)
	for _, ref := range []string{
		"--help", "HEAD", "refs/heads/../bad", "refs/heads/missing", "refs/heads/main",
		"refs/heads/alias", "refs/heads/forge-history-merge", "refs/tags/indirect",
	} {
		reject(ref)
	}
	reject("", fork, tip)
	reject("", tip, "--all")
	chain, err := st.archiveHistory(t.Context(), tip)
	if err != nil {
		t.Fatal(err)
	}
	for _, rev := range []string{
		"", "HEAD", "forge-history~", "forge-history~2", "forge-history^^", root + "^",
		tip + "^{tree}", tip + ":manifest.json", "abc", strings.Repeat("0", len(tip)), tree, fork + "^",
	} {
		if _, err := st.archiveRevision(t.Context(), archive.ArchiveRef, chain, rev); err == nil {
			t.Errorf("accepted revision %q", rev)
		}
	}

	// Simulate a shallow boundary in just the archive, with its parent still on disk.
	if err := os.WriteFile(filepath.Join(st.CommonDir, "shallow"), []byte(tip+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LoadSnapshotPair(t.Context(), "", nil); err == nil || !strings.Contains(err.Error(), "shallow") {
		t.Fatalf("accepted a false root: %v", err)
	}
}

func TestLoadSnapshotPairRejectsInvalidSnapshots(t *testing.T) {
	st, git := historyRepo(t)
	snap := loadFixture(t, "v1_baseline")
	tree := historyTree(t, st, snap)
	root := git("commit-tree", tree, "-m", "root")
	files, err := archive.RenderTree(snap)
	if err != nil {
		t.Fatal(err)
	}
	files[archive.RootReadmePath] = []byte("tampered")
	badTree, err := st.BuildTreeIncremental(t.Context(), "", files)
	if err != nil {
		t.Fatal(err)
	}
	bad := git("commit-tree", badTree.TreeOID, "-p", root, "-m", "bad transcript")
	tip := git("commit-tree", tree, "-p", bad, "-m", "tip")
	git("update-ref", archive.ArchiveRef, tip)
	for _, revs := range [][]string{nil, {root, bad}} {
		if _, err := st.LoadSnapshotPair(t.Context(), "", revs); !errors.Is(err, ErrInvalidArchive) || !strings.Contains(err.Error(), bad) {
			t.Errorf("malformed endpoint %v: %v", revs, err)
		}
	}

	snap.Manifest.Origin.RepositoryID = "999999"
	other := historyTree(t, st, snap)
	foreign := git("commit-tree", other, "-p", root, "-m", "foreign")
	git("update-ref", archive.ArchiveRef, foreign)
	for _, revs := range [][]string{nil, {root, root}, {foreign, foreign}} {
		if _, err := st.LoadSnapshotPair(t.Context(), "", revs); !errors.Is(err, ErrOriginMismatch) {
			t.Errorf("incompatible origin %v: %v", revs, err)
		}
	}

	missingBlob := "100644 blob " + strings.Repeat("1", len(root)) + "\tmanifest.json\n"
	out, err := st.run(t.Context(), nil, strings.NewReader(missingBlob), "mktree", "--missing")
	if err != nil {
		t.Fatal(err)
	}
	missing := git("commit-tree", strings.TrimSpace(string(out)), "-m", "incomplete")
	git("update-ref", archive.ArchiveRef, missing)
	if _, err := st.LoadSnapshotPair(t.Context(), "", nil); !errors.Is(err, ErrMissingObjects) {
		t.Fatalf("missing object: %v", err)
	}
}

func TestArchiveRevisionHexBranchName(t *testing.T) {
	st, git := historyRepo(t)
	tree := historyTree(t, st, loadFixture(t, "v1_baseline"))
	root := git("commit-tree", tree, "-m", "root")
	tip := git("commit-tree", tree, "-p", root, "-m", "tip")
	for _, name := range []string{root, root[:12]} {
		ref := "refs/heads/" + name
		git("update-ref", ref, tip)
		pair, err := st.LoadSnapshotPair(t.Context(), ref, []string{name, ref})
		if err != nil || pair.BeforeOID != root || pair.AfterOID != tip {
			t.Errorf("hex branch %q shadowed commit: %+v, %v", name, pair, err)
		}
	}
}
