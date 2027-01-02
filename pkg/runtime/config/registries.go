// Registry mirrors from a context's registries map, used for image destinations, source pulls and
// the blueprint OCIRepository. The deprecated docker.registries key still works on its own.

package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Constants
// =============================================================================

// AllRegistriesKey is the registries key for hosts that have no entry of their own.
const AllRegistriesKey = "*"

// =============================================================================
// Types
// =============================================================================

// Mirror is where to pull one upstream host from. Location is the endpoint's host, port and path
// without the scheme, and Insecure means the endpoint was http.
type Mirror struct {
	Location string
	Insecure bool
}

// Mirrors maps an upstream host, or AllRegistriesKey, to its mirror. An empty Location turns
// mirroring off for that host.
type Mirrors map[string]Mirror

// RegistrySettings is what a registry client needs from a context. TrustedCAs holds the PEM
// certificates of pki.trusted_cas.
type RegistrySettings struct {
	Mirrors    Mirrors
	TrustedCAs []string
}

// =============================================================================
// Constructor
// =============================================================================

// NewMirrors keys each entry by its local value's host, or by its own key. An entry with no
// endpoint opts its host out of "*". Two different endpoints for one host are an error.
func NewMirrors(registries map[string]cliconfig.Registry) (Mirrors, error) {
	mirrors := make(Mirrors)
	for _, key := range slices.Sorted(maps.Keys(registries)) {
		entry := registries[key]
		mirror := mirrorOf(entry)
		upstream := key
		if entry.Local != nil && *entry.Local != "" {
			upstream = hostOf(*entry.Local)
		}
		other, ok := mirrors[upstream]
		if ok && other.Location != "" && mirror.Location != "" && other != mirror {
			return nil, werror.New(
				fmt.Sprintf("The registries entries give host %s two mirrors: %s and %s.", upstream, other.Location, mirror.Location),
				"Set one mirror for each upstream registry host.",
				nil,
			)
		}
		if mirror.Location != "" || !ok {
			mirrors[upstream] = mirror
		}
	}
	return mirrors, nil
}

// NewRegistrySettings reads the settings from a loaded handler; nil gives empty settings. It skips
// schema defaults, since blueprint sources may be loading a schema concurrently.
func NewRegistrySettings(handler ConfigHandler) (RegistrySettings, error) {
	if handler == nil {
		return RegistrySettings{}, nil
	}
	mirrors, err := NewMirrors(handler.GetHeader().Registries)
	if err != nil {
		return RegistrySettings{}, err
	}
	settings := RegistrySettings{Mirrors: mirrors}
	entries, _ := getValueByPathFromMap(handler.GetSetValues(), []string{"pki", "trusted_cas"}).([]any)
	for _, entry := range entries {
		settings.TrustedCAs = append(settings.TrustedCAs, fmt.Sprint(entry))
	}
	return settings, nil
}

// LoadRegistrySettings loads contextName with a throwaway handler, so the running command's config
// doesn't change. No schema validation runs, and a context with no files gives empty settings.
func LoadRegistrySettings(sh shell.Shell, contextName string) (RegistrySettings, error) {
	handler := NewConfigHandler(sh).(*configHandler)
	handler.schemaValidator = nil
	handler.values = newValuesSource(handler.shims, nil, handler.policy)
	if err := handler.LoadConfigForContext(contextName); err != nil {
		return RegistrySettings{}, err
	}
	return NewRegistrySettings(handler)
}

// =============================================================================
// Public Methods
// =============================================================================

// For returns the mirror of host, falling back to "*". It returns false when there's no mirror, or
// the mirror is the host itself.
func (m Mirrors) For(host string) (Mirror, bool) {
	mirror, ok := m[host]
	if !ok {
		mirror = m[AllRegistriesKey]
	}
	if mirror.Location == "" || hostOf(mirror.Location) == host {
		return Mirror{}, false
	}
	return mirror, true
}

// Any reports whether some host has a mirror.
func (m Mirrors) Any() bool {
	for host := range m {
		if _, ok := m.For(host); ok {
			return true
		}
	}
	return false
}

// OCIURL rewrites an oci:// URL to its mirror and reports whether the mirror is plain http. A URL
// with no mirror, no path or another scheme comes back unchanged.
func (m Mirrors) OCIURL(url string) (string, bool) {
	ref, ok := strings.CutPrefix(url, "oci://")
	if !ok {
		return url, false
	}
	host, path, ok := strings.Cut(ref, "/")
	if !ok {
		return url, false
	}
	mirror, ok := m.For(host)
	if !ok {
		return url, false
	}
	return "oci://" + mirror.Location + "/" + path, mirror.Insecure
}

// CheckRegistriesKeys reports whether the context sets only the deprecated docker.registries.
// Setting both it and registries is an error.
func (c *configHandler) CheckRegistriesKeys() (bool, error) {
	if legacyRegistries(c.data) == nil {
		return false, nil
	}
	if current, _ := c.data["registries"].(map[string]any); len(current) > 0 {
		return false, werror.New(
			"The context sets both registries and docker.registries.",
			"Move the docker.registries entries to registries, then remove docker.registries.",
			nil,
		)
	}
	return true, nil
}

// =============================================================================
// Helpers
// =============================================================================

// mergeRegistries copies docker.registries to registries if only the former is set, so facets have
// one key to read.
func mergeRegistries(values map[string]any) {
	legacy := legacyRegistries(values)
	if legacy == nil {
		return
	}
	if current, _ := values["registries"].(map[string]any); len(current) > 0 {
		return
	}
	values["registries"] = deepCopyValue(legacy)
}

// legacyRegistries returns docker.registries, or nil if it's unset or empty.
func legacyRegistries(values map[string]any) map[string]any {
	docker, _ := values["docker"].(map[string]any)
	legacy, _ := docker["registries"].(map[string]any)
	if len(legacy) == 0 {
		return nil
	}
	return legacy
}

// mirrorOf returns the mirror an entry's endpoint describes, empty if it has none.
func mirrorOf(entry cliconfig.Registry) Mirror {
	if entry.Endpoint == nil {
		return Mirror{}
	}
	endpoint := strings.TrimSpace(*entry.Endpoint)
	return Mirror{
		Location: strings.TrimSuffix(stripScheme(endpoint), "/"),
		Insecure: strings.HasPrefix(strings.ToLower(endpoint), "http://"),
	}
}

// hostOf returns the host, with any port, of value, dropping the scheme and path.
func hostOf(value string) string {
	host, _, _ := strings.Cut(stripScheme(value), "/")
	return host
}

// stripScheme returns value without its URL scheme.
func stripScheme(value string) string {
	if _, rest, found := strings.Cut(value, "://"); found {
		return rest
	}
	return value
}
