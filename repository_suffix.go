package gitops

import (
	"net/url"
	"strings"
)

// gitSuffixCandidate is considered only after a remote reference failure.
func gitSuffixCandidate(repository Repository, err error) string {
	if err == nil {
		return ""
	}
	if repository.Transport != TransportHTTP && repository.Transport != TransportHTTPS {
		return ""
	}
	kind := errorKind(err)
	if kind != ErrorNotFound && kind != ErrorInternal {
		return ""
	}
	parsed, parseErr := url.Parse(repository.URL)
	if parseErr != nil || strings.HasSuffix(strings.ToLower(parsed.Path), ".git") {
		return ""
	}
	parsed.Path += ".git"
	return parsed.String()
}
