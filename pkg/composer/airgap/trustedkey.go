package airgap

import (
	"errors"
	"io/fs"
	"os"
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

// RecordedKey returns the key that the context in directory recorded, for a check of bundle. The project of the context
// is at root. The ignored result is true when the project or the key file is inside the bundle, also through a symlink,
// because a bundle must not supply the key that proves it.
func RecordedKey(bundle, root, directory string) (fingerprint string, ignored bool, err error) {
	top, err := bundleRoot(bundle)
	if err != nil {
		return "", false, err
	}
	name := filepath.Join(directory, TrustedKeyName)
	for _, path := range []string{root, name} {
		inside, err := isInside(top, path)
		if err != nil || inside {
			return "", inside, err
		}
	}
	fingerprint, err = ReadTrustedKey(directory)
	return fingerprint, false, err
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

// =============================================================================
// Helpers
// =============================================================================

// isInside reports whether name, with no symlink in its path, is directory or is inside it. A missing file is not.
// It compares the directories and not their names, because some disks ignore case.
func isInside(directory, name string) (bool, error) {
	top, err := os.Stat(directory)
	if err != nil {
		return false, werror.Wrap(err, "failed to read %s", directory)
	}
	resolved, err := filepath.EvalSymlinks(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err == nil {
		resolved, err = filepath.Abs(resolved)
	}
	if err != nil {
		return false, werror.Wrap(err, "failed to find %s", name)
	}
	for {
		info, err := os.Stat(resolved)
		if err != nil {
			return false, werror.Wrap(err, "failed to read %s", resolved)
		}
		if os.SameFile(top, info) {
			return true, nil
		}
		parent := filepath.Dir(resolved)
		if parent == resolved {
			return false, nil
		}
		resolved = parent
	}
}
