package gitstore

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var scpCredRe = regexp.MustCompile(`^([^/@:\s]+):([^/@\s]+)@`)

// PushRisk describes a configured Git push behavior that could unintentionally publish the selected archive.
type PushRisk struct {
	Remote  string `json:"remote,omitempty"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// InspectPushRisks performs a read-only audit of effective Git push configuration and existing
// remote archive refs, redacting any embedded credentials in URLs.
func (s *Store) InspectPushRisks(ctx context.Context) []PushRisk {
	var risks []PushRisk

	if defOut, err := s.run(ctx, nil, nil, "config", "--get", "push.default"); err == nil {
		if strings.TrimSpace(string(defOut)) == "matching" {
			risks = append(risks, PushRisk{
				Kind:    "push_default_matching",
				Message: fmt.Sprintf("push.default=matching may push %s if present on a remote; prefer explicit refspecs", s.archiveBranch),
			})
		}
	}

	remotesOut, err := s.run(ctx, nil, nil, "remote")
	if err == nil {
		if trimmed := strings.TrimSpace(string(remotesOut)); trimmed != "" {
			for _, remote := range strings.Split(trimmed, "\n") {
				remote = strings.TrimSpace(remote)
				if remote == "" {
					continue
				}
				if mirrorOut, err := s.run(ctx, nil, nil, "config", "--type=bool", "--get", "remote."+remote+".mirror"); err == nil {
					if strings.EqualFold(strings.TrimSpace(string(mirrorOut)), "true") {
						risks = append(risks, PushRisk{
							Remote:  remote,
							Kind:    "mirror_remote",
							Message: fmt.Sprintf("remote %q has mirror=true and will push %s automatically on git push", remote, s.ArchiveRef()),
						})
					}
				}
				if pushSpecsOut, err := s.run(ctx, nil, nil, "config", "--get-all", "remote."+remote+".push"); err == nil {
					for _, spec := range strings.Split(strings.TrimSpace(string(pushSpecsOut)), "\n") {
						spec = strings.TrimSpace(spec)
						if spec == "" || strings.HasPrefix(spec, "^") {
							continue
						}
						if strings.Contains(spec, "*") || spec == ":" || strings.HasPrefix(spec, "+:") {
							risks = append(risks, PushRisk{
								Remote:  remote,
								Kind:    "wildcard_push_refspec",
								Message: fmt.Sprintf("remote %q has broad push refspec %q that may include %s", remote, spec, s.archiveBranch),
							})
						} else if refspecTargetsArchive(spec, s.archiveBranch) {
							risks = append(risks, PushRisk{
								Remote:  remote,
								Kind:    "explicit_archive_push_refspec",
								Message: fmt.Sprintf("remote %q has explicit push refspec %q targeting %s", remote, spec, s.archiveBranch),
							})
						}
					}
				}

				rawFetchURLs := getRawRemoteURLs(ctx, s, remote)
				fetchURLs := getRemoteURLs(ctx, s, remote, false)
				pushURLs := getRemoteURLs(ctx, s, remote, true)
				if len(pushURLs) > 1 {
					redacted := redactURLList(pushURLs)
					risks = append(risks, PushRisk{
						Remote:  remote,
						Kind:    "multiple_push_urls",
						Message: fmt.Sprintf("remote %q resolves to %d push destinations: %s", remote, len(pushURLs), strings.Join(redacted, ", ")),
					})
				} else if len(pushURLs) == 1 && ((len(fetchURLs) == 1 && pushURLs[0] != fetchURLs[0]) || (len(rawFetchURLs) == 1 && pushURLs[0] != rawFetchURLs[0])) {
					origURL := ""
					if len(rawFetchURLs) == 1 {
						origURL = rawFetchURLs[0]
					} else if len(fetchURLs) == 1 {
						origURL = fetchURLs[0]
					}
					risks = append(risks, PushRisk{
						Remote:  remote,
						Kind:    "rewritten_push_url",
						Message: fmt.Sprintf("remote %q push URL %s differs from configured URL %s (check pushurl/insteadOf/pushInsteadOf)", remote, redactURL(pushURLs[0]), redactURL(origURL)),
					})
				}

				trackingRef := trackingStatusPrefix + remote + "/" + s.archiveBranch
				if oid, exists, err := s.ResolveRefStrict(ctx, trackingRef); err == nil && exists {
					risks = append(risks, PushRisk{
						Remote:  remote,
						Kind:    "existing_remote_archive",
						Message: fmt.Sprintf("remote-tracking ref %s already exists (%s)", trackingRef, oid),
					})
				}
			}
		}
	}
	for _, key := range []string{"branch." + s.archiveBranch + ".remote", "branch." + s.archiveBranch + ".pushRemote"} {
		if out, err := s.run(ctx, nil, nil, "config", "--get", key); err == nil {
			if val := strings.TrimSpace(string(out)); val != "" {
				risks = append(risks, PushRisk{
					Remote:  val,
					Kind:    "archive_tracking_configured",
					Message: fmt.Sprintf("%s=%q configures default push tracking for %s", key, val, s.archiveBranch),
				})
			}
		}
	}
	return risks
}

// InspectPushRiskWarnings returns formatted warning messages suitable for CLI output.
func (s *Store) InspectPushRiskWarnings(ctx context.Context) []string {
	risks := s.InspectPushRisks(ctx)
	out := make([]string, 0, len(risks))
	for _, r := range risks {
		out = append(out, r.Message)
	}
	return out
}

func refspecTargetsArchive(spec, branch string) bool {
	s := strings.TrimPrefix(spec, "+")
	src, dst, hasColon := strings.Cut(s, ":")
	sourceMatches := func(ref string) bool {
		return ref == branch || ref == localStatusPrefix+branch || ref == "heads/"+branch
	}
	destMatches := func(ref string) bool {
		return ref == branch || ref == localStatusPrefix+branch
	}
	if hasColon {
		return sourceMatches(src) || destMatches(dst)
	}
	return sourceMatches(s)
}

func getRemoteURLs(ctx context.Context, s *Store, remote string, push bool) []string {
	args := []string{"remote", "get-url", "--all"}
	if push {
		args = append(args, "--push")
	}
	args = append(args, "--", remote)
	out, err := s.run(ctx, nil, nil, args...)
	if err != nil {
		return nil
	}
	var urls []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			urls = append(urls, line)
		}
	}
	return urls
}

func redactURLList(urls []string) []string {
	out := make([]string, len(urls))
	for i, u := range urls {
		out[i] = redactURL(u)
	}
	return out
}

func getRawRemoteURLs(ctx context.Context, s *Store, remote string) []string {
	out, err := s.run(ctx, nil, nil, "config", "--get-all", "remote."+remote+".url")
	if err != nil {
		return nil
	}
	var urls []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			urls = append(urls, line)
		}
	}
	return urls
}

func redactURL(raw string) string {
	if !strings.Contains(raw, "://") && scpCredRe.MatchString(raw) {
		return scpCredRe.ReplaceAllString(raw, "REDACTED@")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return raw
	}
	if u.User != nil {
		u.User = url.User("REDACTED")
	}
	return u.String()
}
