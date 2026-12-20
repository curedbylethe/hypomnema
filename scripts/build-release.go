//go:build ignore

// build-release builds reproducible cross-platform release archives and SHA256SUMS
// for Hypomnema using Go standard library packages only.
//
// Usage:
//
//	go run scripts/build-release.go --version v0.1.0 --commit <sha> --out dist
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type target struct {
	goos    string
	goarch  string
	archive string // "tar.gz" or "zip"
}

var releaseTargets = []target{
	{goos: "darwin", goarch: "arm64", archive: "tar.gz"},
	{goos: "darwin", goarch: "amd64", archive: "tar.gz"},
	{goos: "linux", goarch: "amd64", archive: "tar.gz"},
	{goos: "linux", goarch: "arm64", archive: "tar.gz"},
	{goos: "windows", goarch: "amd64", archive: "zip"},
}

var docFiles = []string{
	"README.md",
	"CHANGELOG.md",
	"LICENSE",
	"NOTICE",
	"docs/archive-contract.md",
	"docs/decisions.md",
	"docs/github-sync.md",
	"docs/releasing.md",
	"docs/storage-engine.md",
	"docs/user-guide.md",
}

var epoch = time.Unix(0, 0).UTC()
var zipEpoch = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
var releaseVersionRe = regexp.MustCompile(`^v[0-9][0-9A-Za-z._+-]*$`)

func main() {
	version := flag.String("version", "", "Release version (e.g. v0.1.0)")
	commit := flag.String("commit", "", "Git commit SHA to embed (optional)")
	buildDate := flag.String("date", "", "Build date string to embed (optional, e.g. 2026-12-20)")
	outDir := flag.String("out", "dist", "Output directory for release archives and SHA256SUMS")
	flag.Parse()

	if strings.TrimSpace(*version) == "" {
		fatalf("--version is required")
	}
	if !releaseVersionRe.MatchString(*version) {
		fatalf("--version must match v<digit> followed by [0-9A-Za-z._+-]")
	}
	for name, val := range map[string]string{"--commit": *commit, "--date": *buildDate} {
		if strings.ContainsAny(val, " \t\r\n") {
			fatalf("%s must not contain whitespace", name)
		}
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fatalf("create output dir: %v", err)
	}

	ldflags := fmt.Sprintf("-s -w -X main.version=%s", *version)
	if *commit != "" {
		ldflags += fmt.Sprintf(" -X main.commit=%s", *commit)
	}
	if *buildDate != "" {
		ldflags += fmt.Sprintf(" -X main.buildDate=%s", *buildDate)
	}

	tmpDir, err := os.MkdirTemp("", "hypomnema-release-*")
	if err != nil {
		fatalf("create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	var checksums []string
	for _, tgt := range releaseTargets {
		binName := "git-forge"
		if tgt.goos == "windows" {
			binName = "git-forge.exe"
		}
		binPath := filepath.Join(tmpDir, tgt.goos+"-"+tgt.goarch+"-"+binName)
		if err := buildBinary(tgt, ldflags, binPath); err != nil {
			fatalf("build %s/%s: %v", tgt.goos, tgt.goarch, err)
		}

		prefix := fmt.Sprintf("hypomnema-%s-%s-%s", *version, tgt.goos, tgt.goarch)
		archiveName := prefix + "." + tgt.archive
		archivePath := filepath.Join(*outDir, archiveName)

		entries, err := collectEntries(prefix, binName, binPath)
		if err != nil {
			fatalf("collect archive entries for %s: %v", archiveName, err)
		}

		var data []byte
		if tgt.archive == "tar.gz" {
			data, err = makeTarGz(entries)
		} else {
			data, err = makeZip(entries)
		}
		if err != nil {
			fatalf("create %s: %v", archiveName, err)
		}
		if err := os.WriteFile(archivePath, data, 0o644); err != nil {
			fatalf("write %s: %v", archivePath, err)
		}

		sum := sha256.Sum256(data)
		checksums = append(checksums, fmt.Sprintf("%s  %s", hex.EncodeToString(sum[:]), archiveName))
		fmt.Printf("built %s (%d bytes, sha256=%s)\n", archiveName, len(data), hex.EncodeToString(sum[:])[:12])
	}

	sort.Slice(checksums, func(i, j int) bool {
		_, ni, _ := strings.Cut(checksums[i], "  ")
		_, nj, _ := strings.Cut(checksums[j], "  ")
		return ni < nj
	})
	sumPath := filepath.Join(*outDir, "SHA256SUMS")
	if err := os.WriteFile(sumPath, []byte(strings.Join(checksums, "\n")+"\n"), 0o644); err != nil {
		fatalf("write SHA256SUMS: %v", err)
	}
	fmt.Printf("wrote %s\n", sumPath)
}

type archiveEntry struct {
	name string
	mode int64
	data []byte
}

func buildBinary(tgt target, ldflags, outPath string) error {
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", ldflags, "-o", outPath, "./cmd/git-forge")
	cmd.Env = append(os.Environ(),
		"CGO_ENABLED=0",
		"GOOS="+tgt.goos,
		"GOARCH="+tgt.goarch,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func collectEntries(prefix, binName, binPath string) ([]archiveEntry, error) {
	binData, err := os.ReadFile(binPath)
	if err != nil {
		return nil, err
	}
	entries := []archiveEntry{
		{name: prefix + "/" + binName, mode: 0o755, data: binData},
	}
	for _, doc := range docFiles {
		data, err := os.ReadFile(doc)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", doc, err)
		}
		entries = append(entries, archiveEntry{
			name: prefix + "/" + filepath.ToSlash(doc),
			mode: 0o644,
			data: data,
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	return entries, nil
}

func makeTarGz(entries []archiveEntry) ([]byte, error) {
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	gw.Header = gzip.Header{
		OS: 255, // unknown/portable
	}
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     e.mode,
			Size:     int64(len(e.data)),
			ModTime:  epoch,
			Uid:      0,
			Gid:      0,
			Uname:    "",
			Gname:    "",
			Format:   tar.FormatUSTAR,
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(e.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func makeZip(entries []archiveEntry) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:     e.name,
			Method:   zip.Deflate,
			Modified: zipEpoch,
		}
		hdr.SetMode(os.FileMode(e.mode))
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return nil, err
		}
		if _, err := io.Copy(w, bytes.NewReader(e.data)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "build-release: "+format+"\n", args...)
	os.Exit(1)
}
