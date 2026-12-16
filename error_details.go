package gitops

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"syscall"
	"unicode"
)

const (
	maximumErrorDetailBytes         = 2048
	errorDetailPrefix               = " Details: "
	filesystemFailureCode           = "git_filesystem_failed"
	filesystemFailureMessage        = "Git could not complete a local filesystem operation."
	filesystemFailureRecommendation = "Check the reported path, filesystem permissions, available disk space, and filename compatibility."
)

var (
	diagnosticURLPattern    = regexp.MustCompile(`(?i)https?://[^\s"<>]+`)
	diagnosticSecretPattern = regexp.MustCompile(`(?i)(token|password|passwd|passphrase|authorization|private_key|secret|api_key)(\s*[=:]\s*)([^\s&";]+)`)
)

// safeErrorDetails exposes structured operating-system facts, never arbitrary
// server error strings, HTTP bodies, URL userinfo, or credential material.
func safeErrorDetails(err error) string {
	var path *os.PathError
	if errors.As(err, &path) {
		return safeDetailText(fmt.Sprintf("%s %q: %s", path.Op, path.Path, safeSystemCause(path.Err)))
	}
	var link *os.LinkError
	if errors.As(err, &link) {
		return safeDetailText(fmt.Sprintf("%s %q -> %q: %s", link.Op, link.Old, link.New, safeSystemCause(link.Err)))
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return safeDetailText(fmt.Sprintf("DNS lookup %q: timeout=%t not_found=%t temporary=%t", dns.Name, dns.IsTimeout, dns.IsNotFound, dns.IsTemporary))
	}
	var network *net.OpError
	if errors.As(err, &network) {
		return safeDetailText(fmt.Sprintf("%s %s: %s", network.Op, network.Net, safeSystemCause(network.Err)))
	}
	var remote *url.Error
	if errors.As(err, &remote) {
		return safeDetailText(fmt.Sprintf("%s: %s", remote.Op, safeSystemCause(remote.Err)))
	}
	var number syscall.Errno
	if errors.As(err, &number) {
		return safeDetailText(number.Error())
	}
	for _, known := range []error{io.EOF, io.ErrUnexpectedEOF, io.ErrClosedPipe} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return ""
}

func safeSystemCause(err error) string {
	var number syscall.Errno
	if errors.As(err, &number) {
		return number.Error()
	}
	switch {
	case errors.Is(err, os.ErrPermission):
		return os.ErrPermission.Error()
	case errors.Is(err, os.ErrNotExist):
		return os.ErrNotExist.Error()
	case errors.Is(err, os.ErrExist):
		return os.ErrExist.Error()
	default:
		return "underlying error details withheld"
	}
}

func safeDetailText(value string) string {
	value = diagnosticURLPattern.ReplaceAllString(value, "[redacted URL]")
	value = diagnosticSecretPattern.ReplaceAllString(value, "${1}${2}[redacted]")
	value = strings.Map(func(character rune) rune {
		if unicode.IsControl(character) {
			return ' '
		}
		return character
	}, value)
	return limitedDiagnosticText(value, maximumErrorDetailBytes)
}
