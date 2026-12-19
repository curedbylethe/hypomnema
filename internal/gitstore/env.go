package gitstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ErrHostileEnvironment indicates an inherited Git environment variable could redirect repository operations.
var ErrHostileEnvironment = errors.New("hostile inherited Git environment variable")

var forbiddenGitEnvVars = map[string]bool{
	"GIT_DIR":                         true,
	"GIT_WORK_TREE":                   true,
	"GIT_COMMON_DIR":                  true,
	"GIT_OBJECT_DIRECTORY":            true,
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_INDEX_FILE":                  true,
	"GIT_NAMESPACE":                   true,
	"GIT_QUARANTINE_PATH":             true,
	"GIT_GRAFT_FILE":                  true,
	"GIT_SHALLOW_FILE":                true,
	"GIT_REPLACE_REF_BASE":            true,
	"GIT_CONFIG":                      true,
	"GIT_CONFIG_PARAMETERS":           true,
	"GIT_CONFIG_COUNT":                true,
	"GIT_CONFIG_GLOBAL":               true,
	"GIT_CONFIG_SYSTEM":               true,
	"GIT_CONFIG_NOSYSTEM":             true,
	"GIT_TEMPLATE_DIR":                true,
}

var allowedParentEnvVars = map[string]bool{
	"PATH":       true,
	"HOME":       true,
	"USER":       true,
	"LOGNAME":    true,
	"TMPDIR":     true,
	"LANG":       true,
	"LC_ALL":     true,
	"LC_CTYPE":   true,
	"TERM":       true,
	"TZ":         true,
	"SYSTEMROOT": true,
	"USERPROFILE": true,
	"HOMEDRIVE":   true,
	"HOMEPATH":    true,
	"TEMP":        true,
	"TMP":         true,
	"COMSPEC":     true,
	"WINDIR":      true,
}

func normalizeEnvKey(key, goos string) string {
	if goos == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

// ValidateInheritedEnv rejects hostile Git redirection/config environment overrides.
// GIT_EXEC_PATH is permitted only when it matches the clean installed git's own --exec-path
// (which Git sets when dispatching `git forge`).
func ValidateInheritedEnv(ctx context.Context, env []string, gitBin string) error {
	return validateInheritedEnvForOS(ctx, env, gitBin, runtime.GOOS)
}

func validateInheritedEnvForOS(ctx context.Context, env []string, gitBin, goos string) error {
	var inheritedExecPath string
	hasExecPath := false

	for _, entry := range env {
		key, val, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		normKey := normalizeEnvKey(key, goos)
		if forbiddenGitEnvVars[normKey] {
			return fmt.Errorf("%w: %s is set", ErrHostileEnvironment, key)
		}
		if normKey == "GIT_EXEC_PATH" {
			if hasExecPath {
				return fmt.Errorf("%w: duplicate GIT_EXEC_PATH entries", ErrHostileEnvironment)
			}
			hasExecPath = true
			inheritedExecPath = val
		}
	}

	if hasExecPath {
		cleanEnv := allowlistedEnvForOS(env, goos)
		cmd := exec.CommandContext(ctx, gitBin, "--exec-path")
		cmd.Env = cleanEnv
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%w: failed to verify GIT_EXEC_PATH: %v", ErrHostileEnvironment, err)
		}
		expected := strings.TrimSpace(out.String())
		cleanInherited := filepath.Clean(inheritedExecPath)
		cleanExpected := filepath.Clean(expected)
		equal := cleanInherited == cleanExpected
		if goos == "windows" {
			equal = strings.EqualFold(cleanInherited, cleanExpected)
		}
		if !equal {
			return fmt.Errorf("%w: GIT_EXEC_PATH=%q does not match installed git --exec-path %q", ErrHostileEnvironment, inheritedExecPath, expected)
		}
	}
	return nil
}

// AllowlistedEnv constructs a minimal child environment stripping all GIT_*, token, and unrelated variables.
func AllowlistedEnv(parentEnv []string) []string {
	return allowlistedEnvForOS(parentEnv, runtime.GOOS)
}

func allowlistedEnvForOS(parentEnv []string, goos string) []string {
	out := make([]string, 0, len(allowedParentEnvVars))
	for _, entry := range parentEnv {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if allowedParentEnvVars[normalizeEnvKey(key, goos)] {
			out = append(out, entry)
		}
	}
	return out
}

// WithArchiveIdentity appends explicit author/committer identity for archive commits and reflogs.
func WithArchiveIdentity(baseEnv []string, timestamp string) []string {
	out := append([]string(nil), baseEnv...)
	out = append(out,
		"GIT_AUTHOR_NAME=Hypomnema Archive",
		"GIT_AUTHOR_EMAIL=hypomnema-archive@localhost",
		"GIT_COMMITTER_NAME=Hypomnema Archive",
		"GIT_COMMITTER_EMAIL=hypomnema-archive@localhost",
	)
	if timestamp != "" {
		out = append(out,
			"GIT_AUTHOR_DATE="+timestamp,
			"GIT_COMMITTER_DATE="+timestamp,
		)
	}
	return out
}
