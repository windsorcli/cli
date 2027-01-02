// vSphere environment for the context, so Terraform and other tools can reach vCenter. This printer
// doesn't set VSPHERE_PASSWORD. Supply it through secrets or your environment.

package env

import (
	"path/filepath"
	"strconv"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Types
// =============================================================================

// VsphereEnvPrinter prints the vSphere environment variables of the context.
type VsphereEnvPrinter struct {
	BaseEnvPrinter
}

// =============================================================================
// Constructor
// =============================================================================

// NewVsphereEnvPrinter returns a VsphereEnvPrinter. It panics if shell or configHandler is nil.
func NewVsphereEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler) *VsphereEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}

	return &VsphereEnvPrinter{
		BaseEnvPrinter: *NewBaseEnvPrinter(shell, configHandler),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// GetEnvVars returns the VSPHERE_* vars and marks them managed. In project mode the provider's
// session cache is kept under the context's .vsphere directory. Server, user and insecure come from
// the vsphere block if set.
func (e *VsphereEnvPrinter) GetEnvVars() (map[string]string, error) {
	envVars := make(map[string]string)
	global := e.shell.IsGlobal()

	if !global {
		configRoot, err := e.configHandler.GetConfigRoot()
		if err != nil {
			return nil, werror.Wrap(err, "error retrieving configuration root directory")
		}
		vsphereDir := filepath.Join(configRoot, ".vsphere")
		envVars["VSPHERE_PERSIST_SESSION"] = "true"
		envVars["VSPHERE_VIM_SESSION_PATH"] = filepath.ToSlash(filepath.Join(vsphereDir, "sessions"))
		envVars["VSPHERE_REST_SESSION_PATH"] = filepath.ToSlash(filepath.Join(vsphereDir, "rest_sessions"))
	}

	cfg := e.configHandler.GetHeader()
	if cfg == nil || cfg.VSphere == nil {
		for key := range envVars {
			e.SetManagedEnv(key)
		}
		return envVars, nil
	}

	v := cfg.VSphere
	if v.Server != nil {
		envVars["VSPHERE_SERVER"] = *v.Server
	}
	if v.User != nil {
		envVars["VSPHERE_USER"] = *v.User
	}
	if v.Insecure != nil {
		envVars["VSPHERE_ALLOW_UNVERIFIED_SSL"] = strconv.FormatBool(*v.Insecure)
	}

	for key := range envVars {
		e.SetManagedEnv(key)
	}

	return envVars, nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ EnvPrinter = (*VsphereEnvPrinter)(nil)
