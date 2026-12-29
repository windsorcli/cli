package airgap

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// The trusted key file records the key that signs the bundles of one context.
// It provides the fingerprint that Inspect compares, so that a later bundle with another key is an error.

// =============================================================================
// Constants
// =============================================================================

// TrustedKeyName is the name of the file with the trusted key in the directory of a context.
const TrustedKeyName = "trusted-bundle-key"

// maxTrustedKeySize is the largest trusted key file that windsor reads.
const maxTrustedKeySize = 1 << 10

// =============================================================================
// Public Methods
// =============================================================================

// ReadTrustedKey returns the key fingerprint that the context in directory recorded, or an empty text when it has none.
func ReadTrustedKey(directory string) (string, error) {
	name := filepath.Join(directory, TrustedKeyName)
	data, err := readStart(name, maxTrustedKeySize)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", werror.Wrap(err, "failed to read %s", name)
	}
	fingerprint := strings.TrimSpace(string(data))
	if err := checkFingerprint(fingerprint); err != nil {
		return "", werror.Wrap(err, "failed to read %s", name)
	}
	return fingerprint, nil
}

// WriteTrustedKey records fingerprint as the trusted key of the context in directory, which must exist.
// It never replaces a different key, because a person must decide that.
func WriteTrustedKey(directory, fingerprint string) error {
	if err := checkFingerprint(fingerprint); err != nil {
		return err
	}
	recorded, err := ReadTrustedKey(directory)
	if err != nil || recorded == fingerprint {
		return err
	}
	name := filepath.Join(directory, TrustedKeyName)
	if recorded != "" {
		return werror.New("the context trusts the key "+recorded+" and not the key "+fingerprint,
			"If the builder of the bundles has a new key, delete "+name+".", nil)
	}
	return werror.Wrap(replaceFile(name, []byte(fingerprint+"\n")), "failed to write %s", name)
}
