// The lock file functions copy the provider lock file of a wrapped module into its wrapper.
// They decide which components install providers only from the lock file of their module.
// A blueprint module must have a lock file, and terraform init checks the providers against it.
// A module of the user project keeps its own lock file when it has one.

package terraform

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/shims"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// LockFileName is the name of the Terraform dependency lock file.
const LockFileName = ".terraform.lock.hcl"

// readOnlyLockFileArg makes terraform init fail when the providers do not agree with the lock file.
const readOnlyLockFileArg = "-lockfile=readonly"

// regenerateModulesHint tells the operator how to restore a module that windsor init did not write.
const regenerateModulesHint = "Run windsor init to regenerate the terraform modules, then run the command again."

// =============================================================================
// Errors
// =============================================================================

// ErrMissingBlueprintLock is the cause of the error for a blueprint module with no lock file.
var ErrMissingBlueprintLock = errors.New("blueprint module has no provider lock file")

// =============================================================================
// Public Methods
// =============================================================================

// IsBlueprintComponent reports whether the module of component comes from a blueprint source.
// A blueprint source is an OCI artifact or a git repository.
// A component with no source, the source "user" or "template", or a local path uses a user module.
func IsBlueprintComponent(component *blueprintv1alpha1.TerraformComponent) bool {
	if component == nil {
		return false
	}
	switch component.Source {
	case "", "user", "template":
		return false
	}
	return !isLocalModuleSource(component.Source)
}

// UsesModuleLock reports whether terraform init checks the providers of component against its module lock file.
// It is true for a blueprint component when command is not tofu.
// OpenTofu is excluded because the blueprint lock files hold only Terraform registry entries.
func UsesModuleLock(component *blueprintv1alpha1.TerraformComponent, command string) bool {
	return IsBlueprintComponent(component) && command != "tofu"
}

// DownloadedModuleDir returns the directory of the module "main" in the modules.json file in tfDataDir.
// Terraform get and terraform init write this file. A relative directory is relative to baseDir.
// It returns "" when modules.json has no module "main".
func DownloadedModuleDir(fs *shims.Shims, tfDataDir, baseDir string) (string, error) {
	manifestPath := filepath.Join(tfDataDir, "modules", "modules.json")
	content, err := fs.ReadFile(manifestPath)
	if err != nil {
		return "", err
	}
	var manifest struct {
		Modules []struct {
			Key string `json:"Key"`
			Dir string `json:"Dir"`
		} `json:"Modules"`
	}
	if err := json.Unmarshal(content, &manifest); err != nil {
		return "", fmt.Errorf("error parsing %s: %w", manifestPath, err)
	}
	for _, module := range manifest.Modules {
		if module.Key == "main" && module.Dir != "" {
			return resolveFrom(baseDir, module.Dir), nil
		}
	}
	return "", nil
}

// SyncModuleLock copies the lock file of the module "main" of the wrapper in wrapperDir into wrapperDir.
// The copy replaces the lock file of the last run. It returns the module directory, or "" when it copied nothing.
// It copies nothing when the wrapper has no main.tf, or when a user module has no lock file.
// A blueprint module with no lock file is an error. tfDataDir holds the modules.json file of the wrapper.
func SyncModuleLock(fs *shims.Shims, component *blueprintv1alpha1.TerraformComponent, wrapperDir, tfDataDir string) (string, error) {
	moduleDir, err := wrappedModuleDir(fs, component, wrapperDir, tfDataDir)
	if err != nil || moduleDir == "" {
		return "", err
	}
	lock, err := fs.ReadFile(filepath.Join(moduleDir, LockFileName))
	if os.IsNotExist(err) {
		if IsBlueprintComponent(component) {
			return "", missingBlueprintLockError(component)
		}
		return "", nil
	}
	if err != nil {
		return "", werror.Wrap(err, "error reading the provider lock file of %s", component.Path)
	}
	if err := fs.WriteFile(filepath.Join(wrapperDir, LockFileName), lock, 0600); err != nil {
		return "", werror.Wrap(err, "error copying the provider lock file of %s", component.Path)
	}
	return moduleDir, nil
}

// =============================================================================
// Helpers
// =============================================================================

// wrappedModuleDir returns the directory of the module "main" in the wrapper main.tf in wrapperDir.
// It returns "" when the wrapper has no main.tf. A local source is relative to wrapperDir.
// For a remote source, it reads the directory from the modules.json file in tfDataDir.
func wrappedModuleDir(fs *shims.Shims, component *blueprintv1alpha1.TerraformComponent, wrapperDir, tfDataDir string) (string, error) {
	mainPath := filepath.Join(wrapperDir, "main.tf")
	content, err := fs.ReadFile(mainPath)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", werror.Wrap(err, "error reading %s", mainPath)
	}
	modules, err := ParseModuleSources(mainPath, content)
	if err != nil {
		return "", werror.Wrap(err, "error parsing %s", mainPath)
	}
	source := ""
	for _, module := range modules {
		if module.Name == "main" && module.Literal {
			source = module.Source
		}
	}
	if source == "" {
		return "", werror.New(fmt.Sprintf("%s has no module \"main\" with a literal source", mainPath), regenerateModulesHint, nil)
	}
	if isLocalModuleSource(source) {
		return resolveFrom(wrapperDir, source), nil
	}
	dir, err := DownloadedModuleDir(fs, tfDataDir, wrapperDir)
	if err != nil || dir == "" {
		return "", werror.New(fmt.Sprintf("module of component %q from %s is not downloaded", component.GetID(), source), regenerateModulesHint, err)
	}
	return dir, nil
}

// isLocalModuleSource reports whether source is an absolute path or a path that starts with ./ or ../.
// It also accepts the backslash forms of a Windows path.
func isLocalModuleSource(source string) bool {
	slashed := strings.ReplaceAll(source, `\`, "/")
	return filepath.IsAbs(source) || strings.HasPrefix(slashed, "/") || strings.HasPrefix(slashed, "./") || strings.HasPrefix(slashed, "../")
}

// resolveFrom returns path when it is absolute, or path joined to base, with the separators of this platform.
func resolveFrom(base, path string) string {
	path = filepath.FromSlash(path)
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

// missingBlueprintLockError returns the error for a blueprint module with no lock file.
func missingBlueprintLockError(component *blueprintv1alpha1.TerraformComponent) error {
	return werror.New(
		fmt.Sprintf("the module of component %q from %s has no %s", component.GetID(), component.Source, LockFileName),
		"Move the blueprint to a newer version. Windsor installs the providers of a blueprint module only from the lock file of the module.",
		ErrMissingBlueprintLock,
	)
}
