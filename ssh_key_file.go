package gitops

import (
	"crypto/x509"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	gitSSH "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"golang.org/x/crypto/ssh"
)

const (
	sshKeyPassphraseMissingCode    = "git_ssh_key_passphrase_missing"
	sshKeyPassphraseMissingMessage = "The SSH private key requires a passphrase."
	sshKeyPassphraseInvalidCode    = "git_ssh_key_passphrase_invalid"
	sshKeyPassphraseInvalidMessage = "The SSH private-key passphrase is incorrect."
	sshKeyInvalidCode              = "git_ssh_key_invalid"
	sshKeyInvalidMessage           = "The SSH private key could not be parsed. Check its format and passphrase."
	sshKeyFileMissingCode          = "git_ssh_key_file_missing"
	sshKeyFileMissingMessage       = "The SSH private-key file or its allowed directory does not exist."
	sshKeyFileDeniedCode           = "git_ssh_key_file_denied"
	sshKeyFileDeniedMessage        = "The service account cannot read the SSH private-key file or directory."
	sshKeyPathUnsafeCode           = "git_ssh_key_path_unsafe"
	sshKeyPathUnsafeMessage        = "The SSH private-key file must be inside the allowed directory."
	sshKeyPathOpenMessage          = "The SSH private-key path cannot be opened safely within the allowed directory."
	sshKeyFileFailedCode           = "git_ssh_key_file_failed"
	sshKeyFileFailedMessage        = "The SSH private-key file could not be opened or read."
	sshKeyFileTypeCode             = "git_ssh_key_file_type"
	sshKeyFileTypeMessage          = "The SSH private-key path must refer to a regular file."
	sshKeyFileTooLargeCode         = "git_ssh_key_file_too_large"
	sshKeyFileTooLargeMessage      = "The SSH private-key file exceeds the supported size limit."
)

const sshKeyPhase = "credential_setup"
const sshKeyRecommendation = "Check the configured key filename, allowed directory, service-account permissions, key format and passphrase."
const maximumSSHPrivateKeyBytes = 65536

func keyFileFailure(code, message string, cause error) error {
	return &OperationError{Kind: ErrorInvalidInput, Cause: cause, Diagnostic: &Diagnostic{Code: code, Phase: sshKeyPhase, Message: message, Recommendation: sshKeyRecommendation, Transport: TransportSSH}}
}

func sshPrivateKeyError(err error) error {
	var operation *OperationError
	if errors.As(err, &operation) {
		return err
	}
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		return keyFileFailure(sshKeyPassphraseMissingCode, sshKeyPassphraseMissingMessage, err)
	}
	if errors.Is(err, x509.IncorrectPasswordError) || strings.Contains(strings.ToLower(err.Error()), "incorrect passphrase") {
		return keyFileFailure(sshKeyPassphraseInvalidCode, sshKeyPassphraseInvalidMessage, err)
	}
	return keyFileFailure(sshKeyInvalidCode, sshKeyInvalidMessage, err)
}

func sshKeyReadError(err error, confined bool) error {
	if errors.Is(err, os.ErrNotExist) {
		return keyFileFailure(sshKeyFileMissingCode, sshKeyFileMissingMessage, err)
	}
	if errors.Is(err, os.ErrPermission) {
		return keyFileFailure(sshKeyFileDeniedCode, sshKeyFileDeniedMessage, err)
	}
	if confined {
		return keyFileFailure(sshKeyPathUnsafeCode, sshKeyPathOpenMessage, err)
	}
	return keyFileFailure(sshKeyFileFailedCode, sshKeyFileFailedMessage, err)
}

func readSSHPrivateKey(path, allowedRoot string) ([]byte, error) {
	var file *os.File
	var err error
	if allowedRoot == "" {
		file, err = os.Open(path)
	} else {
		rootPath, absErr := filepath.Abs(allowedRoot)
		if absErr != nil {
			return nil, sshKeyReadError(absErr, true)
		}
		target := path
		if !filepath.IsAbs(target) {
			target = filepath.Join(rootPath, target)
		}
		rel, relErr := filepath.Rel(rootPath, target)
		if relErr != nil || !filepath.IsLocal(rel) || rel == "." {
			return nil, keyFileFailure(sshKeyPathUnsafeCode, sshKeyPathUnsafeMessage, relErr)
		}
		root, rootErr := os.OpenRoot(rootPath)
		if rootErr != nil {
			return nil, sshKeyReadError(rootErr, true)
		}
		defer root.Close()
		// Root.Open resolves symlinks under the root handle, preventing check/open escape races.
		file, err = root.Open(rel)
	}
	if err != nil {
		return nil, sshKeyReadError(err, allowedRoot != "")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, sshKeyReadError(err, false)
	}
	if !info.Mode().IsRegular() {
		return nil, keyFileFailure(sshKeyFileTypeCode, sshKeyFileTypeMessage, nil)
	}
	data, err := io.ReadAll(io.LimitReader(file, maximumSSHPrivateKeyBytes+1))
	if err != nil {
		return nil, sshKeyReadError(err, false)
	}
	if len(data) > maximumSSHPrivateKeyBytes {
		return nil, keyFileFailure(sshKeyFileTooLargeCode, sshKeyFileTooLargeMessage, nil)
	}
	return data, nil
}

func sshPrivateKeyAuth(user string, data []byte, passphrase string) (*gitSSH.PublicKeys, error) {
	signer, err := ssh.ParsePrivateKey(data)
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) && passphrase != "" {
		signer, err = ssh.ParsePrivateKeyWithPassphrase(data, []byte(passphrase))
	}
	if err != nil {
		return nil, sshPrivateKeyError(err)
	}
	return &gitSSH.PublicKeys{User: user, Signer: signer}, nil
}
