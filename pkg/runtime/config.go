// The Runtime config pipeline: defaults, load from disk, flag overrides and save. Order matters, since
// some defaults are set before the load and can't tell what the files on disk say.

package runtime

import (
	"fmt"
	"maps"
	"os"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Public Methods
// =============================================================================

// ApplyConfigDefaults sets the pre-load defaults. It silently does nothing when the config has no
// platform, isn't loaded and isn't in dev mode, so a premature platform "none" isn't committed.
// A platform in flagOverrides doesn't count for that check.
func (rt *Runtime) ApplyConfigDefaults(flagOverrides ...map[string]any) error {
	if rt.canonicalPlatform() == "" && !rt.ConfigHandler.IsDevMode(rt.ContextName) && !rt.ConfigHandler.IsLoaded() {
		return nil
	}
	return rt.setConfigDefaults(flagOverrides...)
}

// ResolveConfig applies defaults, loads the config from disk and applies flagOverrides on top. A
// legacy "provider" override sets platform. It errors if both registries and docker.registries are
// set, and in dev mode may change platform to incus for colima with vm.runtime incus.
func (rt *Runtime) ResolveConfig(flagOverrides map[string]any) error {
	if flagOverrides == nil {
		flagOverrides = make(map[string]any)
	}
	explicitPlatform, hasExplicitPlatform := explicitPlatformFromOverrides(flagOverrides)
	preLoadOverrides := maps.Clone(flagOverrides)
	if preLoadOverrides == nil {
		preLoadOverrides = make(map[string]any)
	}
	delete(preLoadOverrides, "provider")
	if hasExplicitPlatform {
		preLoadOverrides["platform"] = explicitPlatform
	} else {
		delete(preLoadOverrides, "platform")
	}
	inferredPlatform := rt.inferDevPlatformOverride(preLoadOverrides)
	if !hasExplicitPlatform && inferredPlatform != "" {
		preLoadOverrides["platform"] = inferredPlatform
	}
	if err := rt.ApplyConfigDefaults(preLoadOverrides); err != nil {
		return werror.Wrap(err, "failed to apply config defaults")
	}
	if err := rt.ConfigHandler.LoadConfig(); err != nil {
		return werror.Wrap(err, "failed to load config")
	}
	legacyRegistries, err := rt.ConfigHandler.CheckRegistriesKeys()
	if err != nil {
		return err
	}
	if legacyRegistries {
		fmt.Fprintln(os.Stderr, "\033[33mWarning: docker.registries is deprecated. Move the map to the top-level registries key.\033[0m")
	}
	// Run the defaults again, since the loaded config can change what they resolve to.
	if err := rt.setConfigDefaults(preLoadOverrides); err != nil {
		return werror.Wrap(err, "failed to apply post-load config defaults")
	}
	for key, value := range flagOverrides {
		if key == "provider" {
			continue
		}
		if key == "platform" && !hasExplicitPlatform {
			continue
		}
		if err := rt.ConfigHandler.Set(key, value); err != nil {
			return werror.Wrap(err, "failed to set %s", key)
		}
	}
	if hasExplicitPlatform && explicitPlatform != "" {
		if err := rt.ConfigHandler.Set("platform", explicitPlatform); err != nil {
			return werror.Wrap(err, "failed to set platform")
		}
	}
	// DNS defaults only apply with a workstation, and an unset dns.enabled counts as enabled.
	dnsEnabled := rt.ConfigHandler.Get("dns.enabled")
	if (dnsEnabled == nil || dnsEnabled == true) && rt.ConfigHandler.GetString("workstation.runtime") != "" {
		if rt.ConfigHandler.GetString("dns.domain") == "" {
			_ = rt.ConfigHandler.Set("dns.domain", "test")
		}
		if rt.ConfigHandler.GetString("workstation.runtime") == "docker-desktop" && rt.ConfigHandler.GetString("workstation.dns.address") == "" {
			_ = rt.ConfigHandler.Set("workstation.dns.address", "127.0.0.1")
		}
	}
	if rt.ConfigHandler.IsDevMode(rt.ContextName) {
		platform := rt.ConfigHandler.GetString("platform")
		workstationRuntime := rt.ConfigHandler.GetString("workstation.runtime")
		vmRuntime := rt.ConfigHandler.GetString("vm.runtime", "docker")
		if (platform == "" || platform == "docker") && workstationRuntime == "colima" && vmRuntime == "incus" {
			fmt.Fprintln(os.Stderr, "\033[33mWarning: vm.runtime is deprecated; use platform: incus in your context configuration instead. Support for vm.runtime will be removed in a future version.\033[0m")
			if err := rt.ConfigHandler.Set("platform", "incus"); err != nil {
				return werror.Wrap(err, "failed to set platform to incus")
			}
		}
	}
	return nil
}

// SaveConfig saves the workstation state, then the config. A failure of the first skips the second.
// Without overwrite, an existing values.yaml is left as it is.
func (rt *Runtime) SaveConfig(overwrite ...bool) error {
	if rt.ConfigHandler == nil {
		return fmt.Errorf("runtime not fully initialized: config handler missing")
	}
	if err := rt.ConfigHandler.SaveWorkstationState(); err != nil {
		return werror.Wrap(err, "failed to save workstation state")
	}
	return rt.ConfigHandler.SaveConfig(overwrite...)
}

// =============================================================================
// Private Methods
// =============================================================================

// setConfigDefaults sets dev, workstation.runtime, platform and the default config. An unset platform
// becomes the override, docker or incus in dev mode, and "none" from the default config otherwise.
// Outside dev mode, workstation.runtime is only defaulted on a docker platform override.
func (rt *Runtime) setConfigDefaults(flagOverrides ...map[string]any) error {
	existingPlatform := rt.canonicalPlatform()
	isDevMode := rt.ConfigHandler.IsDevMode(rt.ContextName)

	if isDevMode {
		if err := rt.ConfigHandler.Set("dev", true); err != nil {
			return werror.Wrap(err, "failed to set dev mode")
		}
	}

	workstationRuntime := rt.ConfigHandler.GetString("workstation.runtime")
	hadRuntime := workstationRuntime != ""
	if workstationRuntime == "" && len(flagOverrides) > 0 && flagOverrides[0] != nil {
		if driver, ok := flagOverrides[0]["workstation.runtime"].(string); ok && driver != "" {
			workstationRuntime = driver
		}
	}
	overridePlatform := ""
	if len(flagOverrides) > 0 && flagOverrides[0] != nil {
		if p, ok := flagOverrides[0]["platform"].(string); ok && p != "" {
			overridePlatform = p
		}
	}
	effectivePlatform := overridePlatform
	if effectivePlatform == "" {
		effectivePlatform = existingPlatform
	}
	needsWorkstationRuntime := effectivePlatform == "" || isWorkstationPlatform(effectivePlatform)
	explicitWorkstationPlatform := isWorkstationPlatform(overridePlatform)
	shouldDefaultWorkstationRuntime := isDevMode || explicitWorkstationPlatform
	if shouldDefaultWorkstationRuntime && workstationRuntime == "" {
		// Local Incus runs on colima. Outside dev mode incus may target a remote cluster, so no default.
		if isDevMode && effectivePlatform == "incus" {
			workstationRuntime = "colima"
		} else if needsWorkstationRuntime {
			switch rt.Shims.Goos() {
			case "darwin", "windows":
				workstationRuntime = "docker-desktop"
			default:
				workstationRuntime = "docker"
			}
		}
	}

	if shouldDefaultWorkstationRuntime && !hadRuntime && workstationRuntime != "" {
		if err := rt.ConfigHandler.Set("workstation.runtime", workstationRuntime); err != nil {
			return werror.Wrap(err, "failed to set workstation.runtime")
		}
	}
	vmRuntime := ""
	if len(flagOverrides) > 0 && flagOverrides[0] != nil {
		if r, ok := flagOverrides[0]["vm.runtime"].(string); ok && r != "" {
			vmRuntime = r
		}
	}
	if vmRuntime == "" {
		vmRuntime = rt.ConfigHandler.GetString("vm.runtime", "docker")
	}

	if existingPlatform == "" && isDevMode {
		if overridePlatform != "" {
			if err := rt.ConfigHandler.Set("platform", overridePlatform); err != nil {
				return werror.Wrap(err, "failed to set platform from overrides")
			}
		} else if workstationRuntime == "colima" && vmRuntime == "incus" {
			fmt.Fprintln(os.Stderr, "\033[33mWarning: vm.runtime is deprecated; use platform: incus in your context configuration instead. Support for vm.runtime will be removed in a future version.\033[0m")
			if err := rt.ConfigHandler.Set("platform", "incus"); err != nil {
				return werror.Wrap(err, "failed to set platform to incus")
			}
		} else {
			if err := rt.ConfigHandler.Set("platform", "docker"); err != nil {
				return werror.Wrap(err, "failed to set platform")
			}
		}
	}

	platform := rt.canonicalPlatform()
	defaultConfig := config.DefaultConfig
	if isDevMode && platform != "none" {
		defaultConfig = config.DefaultConfig_Dev
	}
	// Values that are already set win over these defaults.
	if err := rt.ConfigHandler.SetDefault(defaultConfig); err != nil {
		return werror.Wrap(err, "failed to set default config")
	}

	return nil
}

// inferDevPlatformOverride returns "docker", or "incus" for colima with vm.runtime incus. It returns ""
// outside dev mode or when a platform is given or already in config. It runs before the config load,
// so a platform saved on disk usually isn't visible yet.
func (rt *Runtime) inferDevPlatformOverride(flagOverrides map[string]any) string {
	if !rt.ConfigHandler.IsDevMode(rt.ContextName) {
		return ""
	}
	if p, ok := explicitPlatformFromOverrides(flagOverrides); ok && p != "" {
		return ""
	}
	existingPlatform := rt.canonicalPlatform()
	if existingPlatform != "" {
		return ""
	}
	workstationRuntime := ""
	if driver, ok := flagOverrides["workstation.runtime"].(string); ok && driver != "" {
		workstationRuntime = driver
	}
	if workstationRuntime == "" {
		workstationRuntime = rt.ConfigHandler.GetString("workstation.runtime")
	}
	vmRuntime := ""
	if r, ok := flagOverrides["vm.runtime"].(string); ok {
		vmRuntime = r
	}
	if vmRuntime == "" {
		vmRuntime = rt.ConfigHandler.GetString("vm.runtime", "docker")
	}
	if workstationRuntime == "colima" && vmRuntime == "incus" {
		fmt.Fprintln(os.Stderr, "\033[33mWarning: vm.runtime is deprecated; use platform: incus in your context configuration instead. Support for vm.runtime will be removed in a future version.\033[0m")
		return "incus"
	}
	return "docker"
}

// canonicalPlatform returns the platform key from config, which may be empty.
func (rt *Runtime) canonicalPlatform() string {
	return rt.ConfigHandler.GetString("platform")
}

// explicitPlatformFromOverrides returns the "platform" override, or else the legacy "provider" one.
// The bool is true whenever either key is present, even with an empty or non-string value.
func explicitPlatformFromOverrides(flagOverrides map[string]any) (string, bool) {
	if flagOverrides == nil {
		return "", false
	}
	if p, ok := flagOverrides["platform"]; ok {
		if s, ok := p.(string); ok && s != "" {
			return s, true
		}
		return "", true
	}
	if p, ok := flagOverrides["provider"]; ok {
		if s, ok := p.(string); ok && s != "" {
			return s, true
		}
		return "", true
	}
	return "", false
}

// isWorkstationPlatform reports whether platform gets a workstation runtime based on the host OS.
// Only docker does. incus is handled separately in setConfigDefaults.
func isWorkstationPlatform(platform string) bool {
	return platform == "docker"
}
