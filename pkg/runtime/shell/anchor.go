// The project anchor checks are the filesystem checks that windsor init runs before the runtime
// exists. Without a windsor.yaml anchor, init falls back to the global root under $HOME.

package shell

import (
	"os"
	"path/filepath"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Public Functions
// =============================================================================

// EnsureGitRepository returns an actionable error when no .git entry exists in the working directory
// or up to MaxFolderSearchDepth parents. Any Stat failure counts as no .git there.
func EnsureGitRepository() error {
	cwd, err := os.Getwd()
	if err != nil {
		return werror.Wrap(err, "failed to get working directory")
	}
	dir := cwd
	for i := 0; i <= MaxFolderSearchDepth; i++ {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return werror.New("windsor init must run inside a git repository.", "Run 'git init' in the project directory, then run 'windsor init' again.", nil)
}

// EnsureProjectAnchor returns the directory of the nearest windsor.yaml or windsor.yml, which keeps
// windsor init out of global mode. If none is found within MaxFolderSearchDepth parents, it writes a
// minimal windsor.yaml in the working directory.
func EnsureProjectAnchor() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", werror.Wrap(err, "failed to get working directory")
	}
	dir := cwd
	for i := 0; i <= MaxFolderSearchDepth; i++ {
		if _, err := os.Stat(filepath.Join(dir, "windsor.yaml")); err == nil {
			return dir, nil
		}
		if _, err := os.Stat(filepath.Join(dir, "windsor.yml")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if err := os.WriteFile(filepath.Join(cwd, "windsor.yaml"), []byte("version: v1alpha2\n"), 0644); err != nil { // #nosec G306
		return "", err
	}
	return cwd, nil
}
