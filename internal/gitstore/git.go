package gitstore

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// OpenOptions configures opening a Store against an existing Git repository.
type OpenOptions struct {
	GitBin      string
	Env         []string
	ArchiveName string // Empty selects the default archive.
}

// Store wraps isolated Git plumbing operations for one source repository.
type Store struct {
	RepoDir       string
	GitDir        string
	CommonDir     string
	IsBare        bool
	GitBin        string
	BaseEnv       []string
	GitVersion    string
	directRefs    bool
	noLazyFetch   bool
	archiveBranch string
}

// TreeBuildStats tracks incremental subtree reuse during tree construction.
type TreeBuildStats struct {
	TreeOID         string
	SubtreesReused  int
	SubtreesCreated int
	BlobsWritten    int
}

var archiveNameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

var gitVersionRe = regexp.MustCompile(`git version (\d+)\.(\d+)`)

// Open validates the caller's environment, checks Git version compatibility, and discovers
// the repository's absolute git-dir and common-dir without modifying any repository state.
func Open(ctx context.Context, repoDir string, opts OpenOptions) (*Store, error) {
	branch := archive.ArchiveBranch
	if opts.ArchiveName != "" {
		if len(opts.ArchiveName) > 63 || !archiveNameRe.MatchString(opts.ArchiveName) {
			return nil, fmt.Errorf("invalid archive name %q: use 1–63 lowercase ASCII letters or digits, with single hyphens between groups", opts.ArchiveName)
		}
		branch += "-" + opts.ArchiveName
	}
	gitBin := opts.GitBin
	if gitBin == "" {
		resolved, err := exec.LookPath("git")
		if err != nil {
			return nil, fmt.Errorf("git executable not found: %w", err)
		}
		gitBin = resolved
	}
	parentEnv := opts.Env
	if parentEnv == nil {
		parentEnv = os.Environ()
	}
	if err := ValidateInheritedEnv(ctx, parentEnv, gitBin); err != nil {
		return nil, err
	}
	baseEnv := AllowlistedEnv(parentEnv)

	verOut, err := runCmd(ctx, gitBin, baseEnv, "", nil, "--version")
	if err != nil {
		return nil, fmt.Errorf("check git version: %w", err)
	}
	verStr := strings.TrimSpace(string(verOut))
	m := gitVersionRe.FindStringSubmatch(verStr)
	if m == nil {
		return nil, fmt.Errorf("unable to parse git version from %q", verStr)
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < 2 || (major == 2 && minor < 36) {
		return nil, fmt.Errorf("git >= 2.36 required for safe plumbing semantics, got %s", verStr)
	}

	s := &Store{
		GitBin: gitBin, GitVersion: verStr, BaseEnv: baseEnv, archiveBranch: branch,
		directRefs:  major > 2 || minor >= 39,
		noLazyFetch: major > 2 || minor >= 45,
	}
	if !s.noLazyFetch {
		// Older Git can attempt a promisor fetch, so deny every transport.
		s.BaseEnv = append(s.BaseEnv, "GIT_ALLOW_PROTOCOL=")
	}

	absRepo, err := filepath.Abs(repoDir)
	if err != nil {
		return nil, err
	}
	out, err := s.runInRepo(ctx, "-C", absRepo,
		"rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--is-bare-repository")
	if err != nil {
		return nil, fmt.Errorf("discover git repository at %s: %w", absRepo, err)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) != 3 {
		return nil, fmt.Errorf("unexpected rev-parse output (%d lines)", len(lines))
	}
	s.RepoDir = absRepo
	s.GitDir = strings.TrimRight(lines[0], "\r")
	s.CommonDir = strings.TrimRight(lines[1], "\r")
	s.IsBare = strings.TrimRight(lines[2], "\r") == "true"
	return s, nil
}

func (s *Store) gitPrefix(args ...string) []string {
	prefix := []string{"--no-replace-objects"}
	if s.noLazyFetch {
		prefix = append(prefix, "--no-lazy-fetch")
	}
	return append(prefix, args...)
}

// ArchiveRef returns the selected local archive ref.
func (s *Store) ArchiveRef() string {
	return localStatusPrefix + s.archiveBranch
}

func (s *Store) gitArgs(args ...string) []string {
	return append(s.gitPrefix("--git-dir="+s.CommonDir), args...)
}

func (s *Store) runInRepo(ctx context.Context, args ...string) ([]byte, error) {
	return runCmd(ctx, s.GitBin, s.BaseEnv, "", nil, s.gitPrefix(args...)...)
}

func (s *Store) run(ctx context.Context, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	if env == nil {
		env = s.BaseEnv
	}
	return runCmd(ctx, s.GitBin, env, "", stdin, s.gitArgs(args...)...)
}

func (s *Store) runWithWorktree(ctx context.Context, gitDir string, args ...string) ([]byte, error) {
	return s.runInRepo(ctx, append([]string{"--git-dir=" + gitDir}, args...)...)
}

type cmdError struct {
	args   []string
	stderr string
	err    error
}

func (e *cmdError) Error() string {
	msg := strings.TrimSpace(e.stderr)
	if msg == "" {
		return fmt.Sprintf("git %s: %v", strings.Join(e.args, " "), e.err)
	}
	return fmt.Sprintf("git %s: %v: %s", strings.Join(e.args, " "), e.err, msg)
}

func (e *cmdError) Unwrap() error { return e.err }

func runCmd(ctx context.Context, gitBin string, env []string, dir string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, gitBin, args...)
	cmd.Env = env
	if dir != "" {
		cmd.Dir = dir
	}
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), &cmdError{args: args, stderr: stderr.String(), err: err}
	}
	return stdout.Bytes(), nil
}

// ResolveRefStrict returns the target OID of the exact ref without dereferencing symbolic refs
// or matching ref prefixes. Returns ("", false, nil) if ref does not exist.
func (s *Store) ResolveRefStrict(ctx context.Context, ref string) (oid string, exists bool, err error) {
	out, err := s.run(ctx, nil, nil, "for-each-ref", "--format=%(refname)\t%(objectname)", ref)
	if err != nil {
		return "", false, err
	}
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return "", false, nil
	}
	for _, line := range strings.Split(trimmed, "\n") {
		name, val, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "\t")
		if ok && name == ref {
			return val, true, nil
		}
	}
	return "", false, nil
}

// IsSymbolicRef reports whether ref is symbolic and returns its resolved target.
func (s *Store) IsSymbolicRef(ctx context.Context, ref string) (bool, string, error) {
	return s.symbolicRef(ctx, ref, false)
}

// directSymbolicRef also detects symbolic refs Git cannot resolve recursively.
func (s *Store) directSymbolicRef(ctx context.Context, ref string) (bool, string, error) {
	return s.symbolicRef(ctx, ref, true)
}

func (s *Store) symbolicRef(ctx context.Context, ref string, direct bool) (bool, string, error) {
	args := []string{"symbolic-ref", "-q"}
	if direct && s.directRefs {
		args = append(args, "--no-recurse")
	}
	out, err := s.run(ctx, nil, nil, append(args, "--", ref)...)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			switch exitErr.ExitCode() {
			case 1:
				return false, "", nil
			case 128:
				if direct && !s.directRefs {
					if target := s.legacySymbolicTarget(ctx, ref); target != "" {
						return true, target, nil
					}
				}
			}
		}
		return false, "", err
	}
	return true, strings.TrimSpace(string(out)), nil
}

func (s *Store) legacySymbolicTarget(ctx context.Context, ref string) string {
	// Git before 2.39 only stores symbolic refs in the files backend.
	rel := filepath.FromSlash(ref)
	if !strings.HasPrefix(ref, "refs/") || !filepath.IsLocal(rel) {
		return ""
	}
	if _, err := s.run(ctx, nil, nil, "check-ref-format", ref); err != nil {
		return ""
	}
	name := filepath.Join(s.CommonDir, rel)
	info, err := os.Lstat(name)
	if err != nil {
		return ""
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(name)
		if err == nil && strings.HasPrefix(target, "refs/") {
			return target
		}
		return ""
	}
	if !info.Mode().IsRegular() {
		return ""
	}
	file, err := os.Open(name)
	if err != nil {
		return ""
	}
	defer file.Close()
	line, _ := bufio.NewReader(file).ReadSlice('\n')
	target, ok := strings.CutPrefix(string(line), "ref:")
	if !ok {
		return ""
	}
	return strings.TrimSpace(target)
}

// RemoteURL returns the single configured fetch URL for remote without contacting the network.
// It fails if the remote does not exist or resolves to multiple fetch URLs.
func (s *Store) RemoteURL(ctx context.Context, remote string) (string, error) {
	if strings.TrimSpace(remote) == "" {
		return "", fmt.Errorf("remote name is empty")
	}
	out, err := s.run(ctx, nil, nil, "remote", "get-url", "--all", "--", remote)
	if err != nil {
		return "", fmt.Errorf("lookup fetch URL for remote %q: %w", remote, err)
	}
	var urls []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			urls = append(urls, line)
		}
	}
	if len(urls) == 0 {
		return "", fmt.Errorf("remote %q has no fetch URL", remote)
	}
	if len(urls) > 1 {
		return "", fmt.Errorf("remote %q has %d ambiguous fetch URLs", remote, len(urls))
	}
	return urls[0], nil
}

// TreeEntry describes one direct entry of a Git tree object.
type TreeEntry struct {
	Mode string
	Type string
	OID  string
	Name string
}

func parseLSTreeZ(raw []byte) ([]TreeEntry, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	parts := bytes.Split(raw, []byte{0})
	entries := make([]TreeEntry, 0, len(parts))
	for _, rec := range parts {
		if len(rec) == 0 {
			continue
		}
		meta, nameBytes, ok := bytes.Cut(rec, []byte{'\t'})
		if !ok {
			return nil, fmt.Errorf("malformed ls-tree record: %q", string(rec))
		}
		fields := strings.Fields(string(meta))
		if len(fields) != 3 {
			return nil, fmt.Errorf("malformed ls-tree metadata: %q", string(meta))
		}
		entries = append(entries, TreeEntry{
			Mode: fields[0],
			Type: fields[1],
			OID:  fields[2],
			Name: string(nameBytes),
		})
	}
	return entries, nil
}

// ReadTreeBlobs validates that every entry in treeish is a regular 100644 blob and reads all contents
// using a single batched `git cat-file --batch` call.
func (s *Store) ReadTreeBlobs(ctx context.Context, treeish string) (map[string][]byte, error) {
	out, err := s.run(ctx, nil, nil, "ls-tree", "-r", "-z", treeish)
	if err != nil {
		return nil, err
	}
	entries, err := parseLSTreeZ(out)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return map[string][]byte{}, nil
	}

	var batchReq bytes.Buffer
	for _, e := range entries {
		if e.Type != "blob" || e.Mode != "100644" {
			return nil, fmt.Errorf("%w: unexpected entry %q (mode %s, type %s)", ErrInvalidArchive, e.Name, e.Mode, e.Type)
		}
		batchReq.WriteString(e.OID)
		batchReq.WriteByte('\n')
	}

	rawBatch, err := s.run(ctx, nil, &batchReq, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	reader := bufio.NewReader(bytes.NewReader(rawBatch))
	files := make(map[string][]byte, len(entries))
	for _, e := range entries {
		hdr, err := reader.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("%w: truncated cat-file header for %s: %v", ErrMissingObjects, e.Name, err)
		}
		hdr = strings.TrimSuffix(hdr, "\n")
		fields := strings.Fields(hdr)
		if len(fields) == 2 && fields[1] == "missing" {
			return nil, fmt.Errorf("%w: missing blob %s for %s", ErrMissingObjects, e.OID, e.Name)
		}
		if len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("%w: unexpected cat-file header %q for %s", ErrInvalidArchive, hdr, e.Name)
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("%w: invalid blob size in %q", ErrInvalidArchive, hdr)
		}
		content := make([]byte, size)
		if _, err := io.ReadFull(reader, content); err != nil {
			return nil, fmt.Errorf("%w: truncated blob body for %s: %v", ErrMissingObjects, e.Name, err)
		}
		if lf, err := reader.ReadByte(); err != nil || lf != '\n' {
			return nil, fmt.Errorf("%w: missing trailing LF after blob %s", ErrInvalidArchive, e.Name)
		}
		files[e.Name] = content
	}
	return files, nil
}

// HashObjectsBatch writes the supplied files as Git blobs using one `git hash-object -w --no-filters --stdin-paths` call.
func (s *Store) HashObjectsBatch(ctx context.Context, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	var stdin bytes.Buffer
	for _, p := range paths {
		stdin.WriteString(p)
		stdin.WriteByte('\n')
	}
	out, err := s.run(ctx, nil, &stdin, "hash-object", "-w", "--no-filters", "--stdin-paths")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) != len(paths) {
		return nil, fmt.Errorf("hash-object returned %d OIDs for %d paths", len(lines), len(paths))
	}
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], "\r")
	}
	return lines, nil
}

// BuildTreeIncremental writes blobs in one batched hash-object call and builds trees bottom-up
// using at most one `git mktree -z --batch` call per depth level, reusing unchanged subtree OIDs
// from parentTreeish when provided.
func (s *Store) BuildTreeIncremental(ctx context.Context, parentTreeish string, files map[string][]byte) (TreeBuildStats, error) {
	var stats TreeBuildStats
	if len(files) == 0 {
		return stats, fmt.Errorf("%w: cannot build empty archive tree", ErrInvalidArchive)
	}

	// Load existing blob/tree OIDs from parent so unchanged blobs and subtrees are reused directly.
	parentTrees := make(map[string]map[string]TreeEntry)
	if parentTreeish != "" {
		if err := s.loadSubtreeMap(ctx, parentTreeish, parentTrees); err != nil {
			return stats, err
		}
	}

	// Collect all distinct directory paths ("" represents root) and decide which blobs must be written.
	dirs := map[string]bool{"": true}
	dirChildren := make(map[string]map[string]bool)
	var sortedPaths []string
	for p := range files {
		sortedPaths = append(sortedPaths, p)
	}
	sort.Strings(sortedPaths)

	// Stage all blobs in an owner-private temporary directory with generated flat names.
	stageDir, err := os.MkdirTemp("", "hypomnema-stage-*")
	if err != nil {
		return stats, err
	}
	defer os.RemoveAll(stageDir)
	if err := os.Chmod(stageDir, 0o700); err != nil {
		return stats, err
	}

	stagePaths := make([]string, len(sortedPaths))
	for i, rel := range sortedPaths {
		stageFile := filepath.Join(stageDir, fmt.Sprintf("%06d.blob", i))
		if err := os.WriteFile(stageFile, files[rel], 0o600); err != nil {
			return stats, err
		}
		stagePaths[i] = filepath.ToSlash(stageFile)
	}

	// Compute blob OIDs in a single batched hash-object call.
	blobOIDsList, err := s.HashObjectsBatch(ctx, stagePaths)
	if err != nil {
		return stats, err
	}
	stats.BlobsWritten = len(blobOIDsList)

	blobOIDs := make(map[string]string, len(sortedPaths))
	for i, rel := range sortedPaths {
		blobOIDs[rel] = blobOIDsList[i]
		cur := rel
		for {
			dir := path.Dir(cur)
			if dir == "." {
				dir = ""
			}
			base := path.Base(cur)
			dirs[dir] = true
			if dirChildren[dir] == nil {
				dirChildren[dir] = make(map[string]bool)
			}
			dirChildren[dir][base] = true
			if dir == "" {
				break
			}
			cur = dir
		}
	}

	// Group directories by depth (root = 0) and process deepest first.
	maxDepth := 0
	byDepth := make(map[int][]string)
	for d := range dirs {
		depth := 0
		if d != "" {
			depth = strings.Count(d, "/") + 1
		}
		if depth > maxDepth {
			maxDepth = depth
		}
		byDepth[depth] = append(byDepth[depth], d)
	}

	builtTreeOID := make(map[string]string, len(dirs))
	for depth := maxDepth; depth >= 0; depth-- {
		levelDirs := byDepth[depth]
		sort.Strings(levelDirs)

		var needBuild []string
		var batchInput bytes.Buffer

		for _, d := range levelDirs {
			children := make([]TreeEntry, 0, len(dirChildren[d]))
			for name := range dirChildren[d] {
				full := name
				if d != "" {
					full = d + "/" + name
				}
				if subOID, isDir := builtTreeOID[full]; isDir {
					children = append(children, TreeEntry{Mode: "040000", Type: "tree", OID: subOID, Name: name})
				} else {
					children = append(children, TreeEntry{Mode: "100644", Type: "blob", OID: blobOIDs[full], Name: name})
				}
			}
			sortGitTreeEntries(children)

			if parentEntries, ok := parentTrees[d]; ok && entriesMatchMap(children, parentEntries) {
				// Reuse exact existing parent subtree OID without calling mktree.
				oid := lookupDirOID(parentTrees, d)
				if oid != "" {
					builtTreeOID[d] = oid
					stats.SubtreesReused++
					continue
				}
			}

			needBuild = append(needBuild, d)
			for _, e := range children {
				fmt.Fprintf(&batchInput, "%s %s %s\t%s\x00", e.Mode, e.Type, e.OID, e.Name)
			}
			batchInput.WriteByte(0)
		}

		if len(needBuild) == 0 {
			continue
		}
		out, err := s.run(ctx, nil, &batchInput, "mktree", "-z", "--batch")
		if err != nil {
			return stats, err
		}
		lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if len(lines) != len(needBuild) {
			return stats, fmt.Errorf("mktree returned %d tree OIDs for %d directories at depth %d", len(lines), len(needBuild), depth)
		}
		for i, d := range needBuild {
			builtTreeOID[d] = lines[i]
			stats.SubtreesCreated++
		}
	}

	stats.TreeOID = builtTreeOID[""]
	return stats, nil
}

func (s *Store) loadSubtreeMap(ctx context.Context, treeish string, out map[string]map[string]TreeEntry) error {
	outBytes, err := s.run(ctx, nil, nil, "ls-tree", "-r", "-t", "-z", treeish)
	if err != nil {
		return err
	}
	entries, err := parseLSTreeZ(outBytes)
	if err != nil {
		return err
	}
	for _, e := range entries {
		dir := path.Dir(e.Name)
		if dir == "." {
			dir = ""
		}
		m := out[dir]
		if m == nil {
			m = make(map[string]TreeEntry)
			out[dir] = m
		}
		e.Name = path.Base(e.Name)
		m[e.Name] = e
	}
	return nil
}

func lookupDirOID(parentTrees map[string]map[string]TreeEntry, dir string) string {
	if dir == "" {
		return ""
	}
	parent := path.Dir(dir)
	if parent == "." {
		parent = ""
	}
	name := path.Base(dir)
	if m, ok := parentTrees[parent]; ok {
		if e, ok := m[name]; ok && e.Type == "tree" {
			return e.OID
		}
	}
	return ""
}

func entriesMatchMap(entries []TreeEntry, parent map[string]TreeEntry) bool {
	if len(entries) != len(parent) {
		return false
	}
	for _, e := range entries {
		pe, ok := parent[e.Name]
		if !ok || pe != e {
			return false
		}
	}
	return true
}

// sortGitTreeEntries sorts entries using Git's canonical tree sort key:
// directory names sort with a trailing '/'.
func sortGitTreeEntries(entries []TreeEntry) {
	key := func(e TreeEntry) string {
		if e.Type == "tree" {
			return e.Name + "/"
		}
		return e.Name
	}
	sort.Slice(entries, func(i, j int) bool {
		return key(entries[i]) < key(entries[j])
	})
}

// DetectReferenceTransactionHooks reports active reference-transaction hooks without disabling or altering them.
func (s *Store) DetectReferenceTransactionHooks(ctx context.Context) []string {
	var hooks []string
	out, err := s.run(ctx, nil, nil, "hook", "list", "-z", "--show-scope", "reference-transaction")
	if err == nil {
		for _, rec := range bytes.Split(out, []byte{0}) {
			if len(rec) > 0 {
				hooks = append(hooks, string(rec))
			}
		}
		return hooks
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return nil
	}
	// Fallback for Git setups where `git hook list` returns another error: inspect hookdir directly.
	hooksPathOut, hpErr := s.run(ctx, nil, nil, "config", "--get", "core.hooksPath")
	hooksDir := filepath.Join(s.CommonDir, "hooks")
	if hpErr == nil {
		hp := strings.TrimSpace(string(hooksPathOut))
		if hp != "" {
			if filepath.IsAbs(hp) {
				hooksDir = hp
			} else {
				hooksDir = filepath.Join(s.RepoDir, hp)
			}
		}
	}
	candidate := filepath.Join(hooksDir, "reference-transaction")
	if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
		hooks = append(hooks, "hookdir\t"+candidate)
	}
	return hooks
}
