package github

import (
	"fmt"
	"os"
	"strings"
)

// ResolveToken loads a read-only GitHub token from tokenFile (if specified) or environment
// variables HYPOMNEMA_GITHUB_TOKEN, GITHUB_TOKEN, then GH_TOKEN. Missing credentials resolve
// to anonymous access without error.
func ResolveToken(tokenFile string, getenv func(string) string) (token string, source string, err error) {
	if tokenFile != "" {
		data, readErr := os.ReadFile(tokenFile)
		if readErr != nil {
			return "", "", fmt.Errorf("read token file: %w", readErr)
		}
		tok := strings.TrimSpace(string(data))
		if tok == "" {
			return "", "", fmt.Errorf("token file is empty")
		}
		if strings.ContainsAny(tok, "\r\n") {
			return "", "", fmt.Errorf("token file must contain a single-line token")
		}
		return tok, "token_file", nil
	}

	if getenv == nil {
		getenv = os.Getenv
	}
	for _, key := range []string{"HYPOMNEMA_GITHUB_TOKEN", "GITHUB_TOKEN", "GH_TOKEN"} {
		val := strings.TrimSpace(getenv(key))
		if val == "" {
			continue
		}
		if strings.ContainsAny(val, "\r\n") {
			return "", "", fmt.Errorf("environment variable %s contains invalid newline characters", key)
		}
		return val, key, nil
	}
	return "", "anonymous", nil
}

// RedactToken replaces any occurrence of token inside msg with [REDACTED].
func RedactToken(msg, token string) string {
	if token == "" || msg == "" {
		return msg
	}
	return strings.ReplaceAll(msg, token, "[REDACTED]")
}
