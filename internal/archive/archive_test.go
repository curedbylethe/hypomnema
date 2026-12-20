package archive

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func strPtr(s string) *string { return &s }

func TestLoadFixturesAndDeterminism(t *testing.T) {
	for _, dir := range []string{"testdata/v1_baseline", "testdata/v1_incremental"} {
		t.Run(dir, func(t *testing.T) {
			snap, err := LoadFixtureDir(dir)
			if err != nil {
				t.Fatalf("LoadFixtureDir(%s): %v", dir, err)
			}
			tree1, err := RenderTree(snap)
			if err != nil {
				t.Fatalf("RenderTree #1: %v", err)
			}
			tree2, err := RenderTree(snap)
			if err != nil {
				t.Fatalf("RenderTree #2: %v", err)
			}
			if len(tree1) != len(tree2) {
				t.Fatalf("tree length mismatch: %d vs %d", len(tree1), len(tree2))
			}
			for p, b1 := range tree1 {
				if !bytes.Equal(b1, tree2[p]) {
					t.Fatalf("non-deterministic output at %s", p)
				}
			}
			parsed, _, err := ParseAndValidateTree(tree1)
			if err != nil {
				t.Fatalf("ParseAndValidateTree: %v", err)
			}
			if parsed.Issues[0].ID != "9007199254740993123" {
				t.Fatalf("64-bit+ issue ID corrupted: %q", parsed.Issues[0].ID)
			}
			if parsed.PullRequests[0].ID != "1409001234567890123" {
				t.Fatalf("PR ID corrupted: %q", parsed.PullRequests[0].ID)
			}
			if parsed.PullRequests[0].Provider.IssueID != "8728581234567890123" {
				t.Fatalf("PR provider.issue_id corrupted: %q", parsed.PullRequests[0].Provider.IssueID)
			}
			if parsed.PullRequests[0].Head.Repo != nil {
				t.Fatalf("expected null head.repo to remain nil")
			}
			if parsed.Milestones[0].Description == nil || *parsed.Milestones[0].Description != "" {
				t.Fatalf("expected empty milestone description to stay empty string, not nil")
			}
			if parsed.Milestones[0].DueOn != nil {
				t.Fatalf("expected null due_on to stay nil")
			}
		})
	}
}

func TestMarkdownCompleteTranscriptAndSanitization(t *testing.T) {
	snap, err := LoadFixtureDir("testdata/v1_baseline")
	if err != nil {
		t.Fatalf("LoadFixtureDir: %v", err)
	}
	tree, err := RenderTree(snap)
	if err != nil {
		t.Fatalf("RenderTree: %v", err)
	}

	issueMD := string(tree["issues/17/README.md"])
	for _, want := range []string{
		"#### Hijack Attempt",
		"&lt;script&gt;alert(1)&lt;/script&gt;",
		"[image omitted: tracker",
		"click (unsafe link stripped)",
		"Reproduced on macOS arm64.",
		"_null (deleted or unavailable user)_",
		"```\n\n## Conversation Transcript",
	} {
		if !strings.Contains(issueMD, want) {
			t.Errorf("issues/17/README.md missing %q\n--- got ---\n%s", want, issueMD)
		}
	}
	for _, forbid := range []string{
		"<script>",
		"![tracker]",
		"javascript:",
		"\u202e",
	} {
		if strings.Contains(issueMD, forbid) {
			t.Errorf("issues/17/README.md contains unsafe token %q", forbid)
		}
	}

	prMD := string(tree["pulls/42/README.md"])
	for _, want := range []string{
		"Pull Request ID: `1409001234567890123` | Issue ID: `8728581234567890123`",
		"_null (unavailable or deleted fork)_",
		"Review `303` [DISMISSED]",
		"Review `304` [CHANGES_REQUESTED]",
		"Thanks for taking a look!",
		"Use sync.Once here.",
		"Done in the latest push.",
		"Reply to: [`404`](review-comments/404.json)",
		"Line: _null_ | Original line: `42`",
	} {
		if !strings.Contains(prMD, want) {
			t.Errorf("pulls/42/README.md missing %q\n--- got ---\n%s", want, prMD)
		}
	}

	// Extra sanitizer edge cases: reference images, ref defs, obfuscated scheme, bidi, C1 CSI,
	// HTML entity & backslash escapes, nested brackets, blockquote/list ref defs/headings, setext, diff hunk.
	body := strings.Join([]string{
		"![alt][ref]",
		"[ref]: https://evil.example/a.png",
		"[x](ja\tva\nscript:alert(1))",
		"[e1](&#106;avascript:alert(1))",
		"[e2](javascript&colon;alert(1))",
		"[e3](javascript\\:alert(1))",
		"[angle](<javascript:alert(1)>)",
		"![tracker [1]](https://evil.example/pixel.png)",
		"[![alt](https://evil.example/img.png)](javascript:alert(1))",
		"> [click][evil]",
		"> [evil]: javascript:alert(1)",
		">\t[evil2]: javascript:alert(1)",
		">\t# Tab Heading",
		"[click][a\\]b]",
		"[a\\]b]: javascript:alert(1)",
		"[multi\nline](javascript:alert(1))",
		"![tracker\nalt](https://evil.example/pixel.png)",
		"> # Fake Heading",
		"- # List Heading",
		"Setext Title",
		"===",
		"ctrl:\u009b31mFAKE\u009b0m",
		"~~~py",
		"print(1)",
	}, "\n")
	san := SanitizeMarkdownBody(body)
	for _, forbid := range []string{
		"![alt][ref]",
		"script:alert",
		"javascript&colon;",
		"javascript\\:",
		"![tracker [1]]",
		"![tracker",
		"![alt](",
		"> # Fake Heading",
		">\t# Tab Heading",
		"- # List Heading",
		"\n===\n",
		"\u009b",
	} {
		if strings.Contains(san, forbid) {
			t.Errorf("sanitized output contains forbidden token %q\n--- got ---\n%s", forbid, san)
		}
	}
	if !strings.HasSuffix(san, "\n~~~") || !strings.Contains(san, "> #### Fake Heading") || !strings.Contains(san, "- #### List Heading") || !strings.Contains(san, "\\===") {
		t.Fatalf("unexpected sanitized output:\n%s", san)
	}
	hunk := RenderDiffHunk("```danger\n+line")
	if !strings.HasPrefix(hunk, "````diff\n") || !strings.HasSuffix(hunk, "\n````") {
		t.Fatalf("diff hunk fence did not expand past backticks: %q", hunk)
	}
}

func TestStrictJSONCodecAndAdditiveFields(t *testing.T) {
	// Duplicate key at top level and nested level.
	dupTop := []byte(`{"a":1,"a":2}`)
	if _, err := DecodeRawTopLevel(dupTop); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("expected ErrDuplicateKey top-level, got %v", err)
	}
	dupNested := []byte(`{"outer":{"x":1,"x":2}}`)
	if _, err := DecodeRawTopLevel(dupNested); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("expected ErrDuplicateKey nested, got %v", err)
	}
	// Invalid UTF-8.
	badUTF8 := []byte{'"', 0xff, '"'}
	if _, err := DecodeRawTopLevel(badUTF8); !errors.Is(err, ErrInvalidUTF8) {
		t.Fatalf("expected ErrInvalidUTF8, got %v", err)
	}
	// Trailing garbage.
	if _, err := DecodeRawTopLevel([]byte(`{"a":1} {}`)); !errors.Is(err, ErrInvalidJSON) {
		t.Fatalf("expected ErrInvalidJSON on trailing token, got %v", err)
	}
	// Numeric native ID rejected by strict decoding into string field.
	var lbl Label
	if _, err := DecodeStrict([]byte(`{"format_version":1,"kind":"label","id":123,"name":"x","description":null,"color":"ffffff","default":false,"archived":false}`), &lbl); err == nil {
		t.Fatalf("expected error decoding numeric native id")
	}

	// Additive unknown field preserved on round-trip and fails closed if dropped.
	snap, err := LoadFixtureDir("testdata/v1_baseline")
	if err != nil {
		t.Fatal(err)
	}
	snap.Labels[0].Extra = map[string]json.RawMessage{
		"x_future_flag": json.RawMessage(`true`),
	}
	treeWithExtra, err := RenderTree(snap)
	if err != nil {
		t.Fatal(err)
	}
	parsed, details, err := ParseAndValidateTree(treeWithExtra)
	if err != nil {
		t.Fatalf("ParseAndValidateTree with additive field: %v", err)
	}
	if !details.HasAdditiveFields || len(details.AdditiveFiles) != 1 || details.AdditiveFiles[0] != "labels/311.json" {
		t.Fatalf("unexpected additive details: %+v", details)
	}
	if string(parsed.Labels[0].Extra["x_future_flag"]) != "true" {
		t.Fatalf("additive field lost on parse")
	}

	// Dropping the unknown field fails CheckTreeAdditivePreservation.
	snap.Labels[0].Extra = nil
	treeDropped, err := RenderTree(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckTreeAdditivePreservation(treeWithExtra, treeDropped); !errors.Is(err, ErrAdditiveFieldLoss) {
		t.Fatalf("expected ErrAdditiveFieldLoss, got %v", err)
	}

	// Lone UTF-16 surrogate rejected.
	if _, err := DecodeRawTopLevel([]byte(`{"x":"\uD800"}`)); !errors.Is(err, ErrInvalidUTF8) {
		t.Fatalf("expected ErrInvalidUTF8 for lone surrogate, got %v", err)
	}
	// Case-insensitive collision against known field rejected.
	var m Manifest
	if _, err := DecodeStrict([]byte(`{"format_version":2,"FORMAT_VERSION":1}`), &m); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for wrong-case known key, got %v", err)
	}
	// Nested additive unknown field drop fails CheckAdditivePreservationForType while optional known fields may be omitted.
	oldNested := []byte(`{"format_version":1,"origin":{"provider":"github","tenant_id":"t-1"},"coverage":{"issues":{"mode":"full","stored":0,"recovered_gaps":0,"checkpoint":"2026-12-18T10:00:00Z"}}}`)
	newNestedDropped := []byte(`{"format_version":1,"origin":{"provider":"github"},"coverage":{"issues":{"mode":"full","stored":0,"recovered_gaps":0}}}`)
	if err := CheckAdditivePreservationForType(oldNested, newNestedDropped, reflect.TypeOf(Manifest{})); !errors.Is(err, ErrAdditiveFieldLoss) {
		t.Fatalf("expected ErrAdditiveFieldLoss for dropped nested key, got %v", err)
	}
	oldOptOmit := []byte(`{"format_version":1,"origin":{"provider":"github"},"coverage":{"issues":{"mode":"full","stored":0,"recovered_gaps":0,"checkpoint":"2026-12-18T10:00:00Z"}}}`)
	newOptOmit := []byte(`{"format_version":1,"origin":{"provider":"github"},"coverage":{"issues":{"mode":"full","stored":0,"recovered_gaps":0}}}`)
	if err := CheckAdditivePreservationForType(oldOptOmit, newOptOmit, reflect.TypeOf(Manifest{})); err != nil {
		t.Fatalf("optional known nested field omission must be allowed, got %v", err)
	}
	// Nested case-insensitive collision rejected.
	if _, err := DecodeStrict([]byte(`{"format_version":1,"origin":{"PROVIDER":"github"}}`), &m); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for nested wrong-case key, got %v", err)
	}
	// Also verify Unicode long-s fold collision, slice/omitted-struct/extra-coverage additive loss,
	// scanned_parent_numbers: null, and repo missing private.
	var mLongS Manifest
	if _, err := DecodeStrict([]byte(`{"format_version":1,"origin":{"repository_id":"123","repoſitory_id":"999","slug":"acme/widget","ſlug":"evil/repo"}}`), &mLongS); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for Unicode long-s key fold collision, got %v", err)
	}
	if err := CheckAdditivePreservationForType(
		[]byte(`{"format_version":1,"unconfirmed":[{"path":"issues/17/record.json","x_probe":"410"}]}`),
		[]byte(`{"format_version":1,"unconfirmed":[{"path":"issues/17/record.json"}]}`),
		reflect.TypeOf(Manifest{}),
	); !errors.Is(err, ErrAdditiveFieldLoss) {
		t.Fatalf("expected ErrAdditiveFieldLoss for dropped slice element additive field, got %v", err)
	}
	if err := CheckAdditivePreservationForType(
		[]byte(`{"format_version":1,"provider":{"x_future":"keep"}}`),
		[]byte(`{"format_version":1}`),
		reflect.TypeOf(Issue{}),
	); !errors.Is(err, ErrAdditiveFieldLoss) {
		t.Fatalf("expected ErrAdditiveFieldLoss for omitted optional struct with unknown key, got %v", err)
	}
	if err := CheckAdditivePreservationForType(
		[]byte(`{"format_version":1,"coverage":{"discussions":{"mode":"full","stored":0,"recovered_gaps":0}}}`),
		[]byte(`{"format_version":1,"coverage":{}}`),
		reflect.TypeOf(Manifest{}),
	); !errors.Is(err, ErrAdditiveFieldLoss) {
		t.Fatalf("expected ErrAdditiveFieldLoss for dropped extra coverage family, got %v", err)
	}
	if err := validateManifestNestedRaw([]byte(`{"producer":{"name":"h","version":"1"},"origin":{"provider":"github","instance":"github.com","repository_id":"1","owner_id":"1","slug":"a/b","visibility":"public"},"access":{"class":"fixture","features":{"has_issues":true,"has_pull_requests":true}},"run":{"mode":"full","start":"2026-12-18T10:00:00Z","end":"2026-12-18T10:00:00Z","overlap_seconds":0},"coverage":{"issues":{"mode":"full","stored":0,"recovered_gaps":0,"scanned_parent_numbers":null}},"unconfirmed":[],"limitations":[],"markdown":{"mode":"complete_transcript"}}`)); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for scanned_parent_numbers: null, got %v", err)
	}
	if err := validatePullNestedRaw([]byte(`{"base":{"ref":"main","sha":"b","label":"a:main","repo":{"id":"1","full_name":"a/b"}},"head":{"ref":"f","sha":"c","label":"f","repo":null},"provider":{"issue_id":"2"}}`)); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for repo missing private, got %v", err)
	}
	// filters: null rejected by validateManifestNestedRaw.
	if err := validateManifestNestedRaw([]byte(`{"producer":{"name":"h","version":"1"},"origin":{"provider":"github","instance":"github.com","repository_id":"1","owner_id":"1","slug":"a/b","visibility":"public"},"access":{"class":"fixture","features":{"has_issues":true,"has_pull_requests":true}},"run":{"mode":"full","start":"2026-12-18T10:00:00Z","end":"2026-12-18T10:00:00Z","overlap_seconds":0,"filters":null},"coverage":{},"unconfirmed":[],"limitations":[],"markdown":{"mode":"complete_transcript"}}`)); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for filters: null, got %v", err)
	}
	// Omitted required field, null array field, and extra/negative coverage rejected in LoadFixtureDir / Validate.
	if err := CheckRequiredKeys([]byte(`{"format_version":1,"kind":"label","id":"1","name":"a","description":null,"color":"ffffff","default":false}`),
		[]string{"format_version", "kind", "id", "name", "description", "color", "default", "archived"}, nil); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for omitted required key, got %v", err)
	}
	negSnap := *snap
	negSnap.Manifest.Coverage = map[string]FamilyCoverage{}
	for k, v := range snap.Manifest.Coverage {
		negSnap.Manifest.Coverage[k] = v
	}
	negSnap.Manifest.Coverage["extra"] = FamilyCoverage{Mode: "bogus", Stored: -1}
	if err := negSnap.Validate(); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid extra coverage family, got %v", err)
	}
	negPages := -1
	negSnap.Manifest.Coverage = map[string]FamilyCoverage{}
	for k, v := range snap.Manifest.Coverage {
		negSnap.Manifest.Coverage[k] = v
	}
	c := negSnap.Manifest.Coverage["issues"]
	c.Pages = &negPages
	negSnap.Manifest.Coverage["issues"] = c
	if err := negSnap.Validate(); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for negative pages, got %v", err)
	}
	nilArrSnap := *snap
	nilArrSnap.Manifest.Limitations = nil
	if err := nilArrSnap.Validate(); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for nil limitations, got %v", err)
	}
}

func TestValidationRejectsInvalidSnapshots(t *testing.T) {
	mustLoad := func(t *testing.T) *Snapshot {
		t.Helper()
		s, err := LoadFixtureDir("testdata/v1_baseline")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	cases := []struct {
		name    string
		mutate  func(*Snapshot)
		wantErr error
	}{
		{
			name:    "unsupported version",
			mutate:  func(s *Snapshot) { s.Manifest.FormatVersion = 2 },
			wantErr: ErrUnsupportedVersion,
		},
		{
			name:    "global complete field rejected",
			mutate:  func(s *Snapshot) { s.Manifest.Extra = map[string]json.RawMessage{"complete": json.RawMessage("true")} },
			wantErr: ErrValidation,
		},
		{
			name:    "pending review rejected",
			mutate:  func(s *Snapshot) { s.Reviews[0].State = "PENDING" },
			wantErr: ErrValidation,
		},
		{
			name: "checkpoint after run.start",
			mutate: func(s *Snapshot) {
				cov := s.Manifest.Coverage["issue_comments"]
				cov.Checkpoint = strPtr("2026-12-18T10:00:01Z")
				s.Manifest.Coverage["issue_comments"] = cov
			},
			wantErr: ErrValidation,
		},
		{
			name: "stored count mismatch",
			mutate: func(s *Snapshot) {
				cov := s.Manifest.Coverage["labels"]
				cov.Stored = 99
				s.Manifest.Coverage["labels"] = cov
			},
			wantErr: ErrValidation,
		},
		{
			name:    "issue and PR number collision",
			mutate:  func(s *Snapshot) { s.Issues[0].Number = 42 },
			wantErr: ErrValidation,
		},
		{
			name:    "PR provider.issue_id collides with issue ID",
			mutate:  func(s *Snapshot) { s.PullRequests[0].Provider.IssueID = s.Issues[0].ID },
			wantErr: ErrValidation,
		},
		{
			name:    "broken label_id link",
			mutate:  func(s *Snapshot) { s.Issues[0].LabelIDs = []string{"999"} },
			wantErr: ErrValidation,
		},
		{
			name:    "broken review_id link",
			mutate:  func(s *Snapshot) { s.ReviewComments[0].ReviewID = strPtr("999") },
			wantErr: ErrValidation,
		},
		{
			name: "inline reply cycle",
			mutate: func(s *Snapshot) {
				s.ReviewComments[0].InReplyToID = strPtr("405")
				s.ReviewComments[1].InReplyToID = strPtr("404")
			},
			wantErr: ErrValidation,
		},
		{
			name: "broken unconfirmed path",
			mutate: func(s *Snapshot) {
				s.Manifest.Unconfirmed = []UnconfirmedRecord{{
					Path: "issues/99/record.json", Since: "2026-12-18T10:00:00Z", LastSeen: "2026-12-18T10:00:00Z",
					Reason: "absent_in_full_scan", Evidence: "missing",
				}}
			},
			wantErr: ErrValidation,
		},
		{
			name: "patch sha256 mismatch",
			mutate: func(s *Snapshot) {
				patch := []byte("diff --git a/x b/x\n")
				sum := sha256.Sum256([]byte("other"))
				s.PullRequests[0].Provider.Patch = &PatchArtifact{
					Path: "pulls/42/change.patch", MediaType: "application/vnd.github.patch",
					BaseSHA: "b", HeadSHA: "c", ObservedAt: "2026-12-18T10:00:00Z",
					ByteLength: int64(len(patch)), SHA256: hex.EncodeToString(sum[:]), State: "current",
				}
				s.Patches = map[int64][]byte{42: patch}
				cov := s.Manifest.Coverage["patches"]
				cov.Mode = "full"
				cov.LastFull = strPtr("2026-12-18T10:00:00Z")
				cov.ExclusionReason = nil
				cov.Stored = 1
				s.Manifest.Coverage["patches"] = cov
			},
			wantErr: ErrValidation,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := mustLoad(t)
			tc.mutate(s)
			err := s.Validate()
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected error %v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestDisabledIssuesWithPullRequestsAndValidPatch(t *testing.T) {
	s, err := LoadFixtureDir("testdata/v1_baseline")
	if err != nil {
		t.Fatal(err)
	}
	s.Manifest.Access.Features.HasIssues = false
	patch := []byte("From abc Mon Sep 17 00:00:00 2001\nSubject: test\n")
	sum := sha256.Sum256(patch)
	s.PullRequests[0].Provider.Patch = &PatchArtifact{
		Path: "pulls/42/change.patch", MediaType: "application/vnd.github.patch",
		BaseSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", HeadSHA: "cccccccccccccccccccccccccccccccccccccccc",
		ObservedAt: "2026-12-18T10:00:00Z", ByteLength: int64(len(patch)),
		SHA256: hex.EncodeToString(sum[:]), State: "current",
	}
	s.Patches = map[int64][]byte{42: patch}
	cov := s.Manifest.Coverage["patches"]
	cov.Mode = "full"
	cov.LastFull = strPtr("2026-12-18T10:00:00Z")
	cov.ExclusionReason = nil
	cov.Stored = 1
	s.Manifest.Coverage["patches"] = cov

	tree, err := RenderTree(s)
	if err != nil {
		t.Fatalf("RenderTree: %v", err)
	}
	if _, _, err := ParseAndValidateTree(tree); err != nil {
		t.Fatalf("ParseAndValidateTree: %v", err)
	}

	// Tampered README and tampered schema must fail verification.
	badReadme := cloneBytesMap(tree)
	badReadme["issues/17/README.md"] = append(badReadme["issues/17/README.md"], []byte("tampered\n")...)
	if _, _, err := ParseAndValidateTree(badReadme); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected error on tampered README, got %v", err)
	}
	badSchema := cloneBytesMap(tree)
	badSchema[SchemaRecordPath] = []byte("{}")
	if _, _, err := ParseAndValidateTree(badSchema); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected error on tampered schema, got %v", err)
	}
}

func TestPathValidation(t *testing.T) {
	for _, bad := range []string{"", "/abs", "../escape", "issues/017/record.json", "issues/17\\record.json", "issues/17/extra.json", "unknown.txt"} {
		if _, err := ClassifyPath(bad); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ClassifyPath(%q) expected ErrInvalidPath, got %v", bad, err)
		}
	}
}

func TestValidateAndDecodeJSONStrict(t *testing.T) {
	// Arrays, objects, and integers exceeding float64 exact precision.
	var arr []struct {
		ID json.Number `json:"id"`
	}
	if err := DecodeJSONStrict([]byte(`[{"id":9007199254740993123}]`), &arr); err != nil {
		t.Fatalf("DecodeJSONStrict array: %v", err)
	}
	if len(arr) != 1 || arr[0].ID.String() != "9007199254740993123" {
		t.Fatalf("expected exact >2^53 integer, got %+v", arr)
	}

	var obj map[string]any
	if err := DecodeJSONStrict([]byte(`{"ok":true}`), &obj); err != nil {
		t.Fatalf("DecodeJSONStrict object: %v", err)
	}

	cases := []struct {
		name    string
		raw     []byte
		wantErr error
	}{
		{name: "invalid_utf8", raw: []byte{'"', 0xff, '"'}, wantErr: ErrInvalidUTF8},
		{name: "lone_high_surrogate", raw: []byte(`{"s":"\uD800"}`), wantErr: ErrInvalidUTF8},
		{name: "lone_low_surrogate", raw: []byte(`{"s":"\uDC00"}`), wantErr: ErrInvalidUTF8},
		{name: "top_dup_key", raw: []byte(`{"a":1,"a":2}`), wantErr: ErrDuplicateKey},
		{name: "nested_dup_key", raw: []byte(`[{"x":{"a":1,"a":2}}]`), wantErr: ErrDuplicateKey},
		{name: "trailing_token", raw: []byte(`{"a":1} {}`), wantErr: ErrInvalidJSON},
		{name: "truncated", raw: []byte(`{"a":`), wantErr: ErrInvalidJSON},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateJSONStrict(tc.raw); !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateJSONStrict(%s): expected %v, got %v", tc.name, tc.wantErr, err)
			}
			var out any
			if err := DecodeJSONStrict(tc.raw, &out); !errors.Is(err, tc.wantErr) {
				t.Fatalf("DecodeJSONStrict(%s): expected %v, got %v", tc.name, tc.wantErr, err)
			}
		})
	}
}

func cloneBytesMap(in map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(in))
	for k, v := range in {
		out[k] = append([]byte(nil), v...)
	}
	return out
}

func TestValidateManifestUnconfirmed(t *testing.T) {
	snapshot, err := LoadFixtureDir("testdata/v1_incremental")
	if err != nil {
		t.Fatal(err)
	}
	valid := snapshot.Manifest.Unconfirmed[0]
	badSince, badLastSeen, badReason, badEvidence := valid, valid, valid, valid
	badSince.Since = "yesterday"
	badLastSeen.LastSeen = "today"
	badReason.Reason = "unknown"
	badEvidence.Evidence = " "
	for name, entries := range map[string][]UnconfirmedRecord{
		"since":     {badSince},
		"last_seen": {badLastSeen},
		"reason":    {badReason},
		"evidence":  {badEvidence},
		"duplicate": {valid, valid},
	} {
		t.Run(name, func(t *testing.T) {
			manifest := snapshot.Manifest
			manifest.Unconfirmed = entries
			if err := ValidateManifest(&manifest); err == nil {
				t.Fatal("invalid unconfirmed entry accepted")
			}
		})
	}
}
