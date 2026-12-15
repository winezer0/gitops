package gitops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing/transport"
)

const maximumSSHDiagnosticBytes = 8192

// sshDiagnosticBuffer drains stderr while retaining a bounded tail.
type sshDiagnosticBuffer struct {
	mu   sync.Mutex
	text []byte
}

func (buffer *sshDiagnosticBuffer) Write(value []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	if len(value) >= maximumSSHDiagnosticBytes {
		buffer.text = append(buffer.text[:0], value[len(value)-maximumSSHDiagnosticBytes:]...)
	} else {
		if overflow := len(buffer.text) + len(value) - maximumSSHDiagnosticBytes; overflow > 0 {
			copy(buffer.text, buffer.text[overflow:])
			buffer.text = buffer.text[:len(buffer.text)-overflow]
		}
		buffer.text = append(buffer.text, value...)
	}
	return len(value), nil
}

func (buffer *sshDiagnosticBuffer) repositoryUnavailable() bool {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	message := strings.ToLower(string(buffer.text))
	for _, marker := range []string{"the project you were looking for could not be found", "repository not found", "does not appear to be a git repository"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func (session *goGitSSHSession) referenceError(ctx context.Context, decodeError error) error {
	deadlineExpired := !session.deadline.IsZero() && !time.Now().Before(session.deadline)
	// Protocol decoding failed: terminate the unusable transport before joining its workers.
	session.closeResources()
	if err := ctx.Err(); err != nil {
		return err
	}
	// Socket deadlines can fire before the context timer publishes ctx.Err().
	if deadlineExpired {
		return context.DeadlineExceeded
	}
	if session.stderr.repositoryUnavailable() {
		return fmt.Errorf("read SSH advertised references: %w", errors.Join(transport.ErrRepositoryNotFound, decodeError, session.waitError))
	}
	return fmt.Errorf("read SSH advertised references: %w", errors.Join(decodeError, session.waitError))
}
