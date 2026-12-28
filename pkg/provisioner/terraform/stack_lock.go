// The lock functions of the TerraformStack copy the provider lock file of a module into its wrapper.
// Windsor runs terraform init with no -upgrade, so providers come from the lock file of the module.
// A blueprint module must have a lock file, and init checks the providers against it.
// A module of the user project keeps its own lock file.

package terraform

import (
	"context"
	"fmt"
	"runtime"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	terraformruntime "github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Constants
// =============================================================================

// providerChecksumMarker identifies the Terraform error for a provider package that does not match the lock file.
const providerChecksumMarker = "doesn't match any of the checksums previously recorded in the dependency lock file"

// providerDependencyChangeMarker identifies the Terraform error for a read-only lock file that lacks a required provider.
const providerDependencyChangeMarker = "Provider dependency changes detected"

// =============================================================================
// Types
// =============================================================================

// ProviderChecksumError reports a provider package that does not match the checksums in the lock file.
// The lock file can lack a hash for this platform, or the package can have changed under the same version.
type ProviderChecksumError struct {
	ComponentID string
	Source      string
	Err         error
}

// =============================================================================
// Public Methods
// =============================================================================

// Error returns the component, the source, and the terraform init output.
func (e *ProviderChecksumError) Error() string {
	source := ""
	if e.Source != "" {
		source = " from " + e.Source
	}
	return fmt.Sprintf("a provider package of component %q%s does not match the provider lock file: %v", e.ComponentID, source, e.Err)
}

// Unwrap returns the terraform init error.
func (e *ProviderChecksumError) Unwrap() error {
	return e.Err
}

// =============================================================================
// Private Methods
// =============================================================================

// syncProviderLock copies the lock file of the wrapped module of a scratch component into the wrapper.
// It returns the module directory when it copied a lock file. It copies nothing for a component that
// runs in place, or under OpenTofu. Under OpenTofu, a blueprint component writes one warning per run.
func (s *TerraformStack) syncProviderLock(ctx context.Context, component *blueprintv1alpha1.TerraformComponent, terraformVars map[string]string) (string, error) {
	if !isScratchComponent(component) {
		return "", nil
	}
	if s.runtime.ToolsManager.GetTerraformCommand() == "tofu" {
		if terraformruntime.IsBlueprintComponent(component) {
			s.warnUncheckedProviderHashes(ctx)
		}
		return "", nil
	}
	return terraformruntime.SyncModuleLock(&s.shims.Shims, component, component.FullPath, terraformVars["TF_DATA_DIR"])
}

// warnUncheckedProviderHashes warns once per run that OpenTofu installs blueprint providers with no
// check against the blueprint lock files.
func (s *TerraformStack) warnUncheckedProviderHashes(ctx context.Context) {
	s.openTofuLockWarning.Do(func() {
		presenter.Warn(ctx, "Windsor does not check provider hashes against the blueprint lock files under OpenTofu. These lock files hold only Terraform registry entries.")
	})
}

// =============================================================================
// Helpers
// =============================================================================

// initLockError classifies the output of a failed terraform init, where Terraform output enters Windsor.
// It returns a typed error for a lock file failure, or nil for any other failure.
// lockDir is the module directory that syncProviderLock copied the lock file from.
//   - A provider package that does not match the lock file needs a hash for this platform, or is a possible supply chain fault.
//   - A blueprint lock file that does not agree with the module needs a newer blueprint version.
//   - A stale lock file of the user project gets the remediation from staleProviderLockHint.
func initLockError(component *blueprintv1alpha1.TerraformComponent, lockDir string, err error) error {
	message := fmt.Sprintf("error running terraform init for %s: %v", component.Path, err)
	text := strings.Join(strings.Fields(err.Error()), " ")
	blueprintLock := lockDir != "" && terraformruntime.IsBlueprintComponent(component)
	switch {
	case strings.Contains(text, providerChecksumMarker):
		checksumErr := &ProviderChecksumError{ComponentID: component.GetID(), Source: component.Source, Err: err}
		return werror.New(checksumErr.Error(), providerChecksumHint(runtime.GOOS+"_"+runtime.GOARCH), checksumErr)
	case blueprintLock && (isStaleProviderLockError(err) || strings.Contains(text, providerDependencyChangeMarker)):
		return werror.New(
			fmt.Sprintf("the lock file of component %q%s does not agree with the provider requirements of its module: %v", component.GetID(), sourceSuffix(component), err),
			"Move the blueprint to a newer version.",
			err,
		)
	case isStaleProviderLockError(err):
		return werror.New(message, staleProviderLockHint(component, lockDir), err)
	}
	return nil
}

// providerChecksumHint tells the operator how to find out why a provider package does not match the lock file.
func providerChecksumHint(platform string) string {
	return fmt.Sprintf("Make sure that the lock file has a hash for %[1]s. If it has no hash, run 'terraform providers lock -platform=%[1]s' in the module source. "+
		"If it has one, the provider package changed under the same version, which can be a supply chain attack. "+
		"Do not go around this check. Examine your provider mirror if you use one.", platform)
}

// sourceSuffix returns " from <source>" for a component with a source, or "" for a component without one.
func sourceSuffix(component *blueprintv1alpha1.TerraformComponent) string {
	if component.Source == "" {
		return ""
	}
	return " from " + component.Source
}
