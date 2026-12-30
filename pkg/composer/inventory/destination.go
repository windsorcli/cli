// The destination rules give each artifact the place a relocation tool copies it to.
// It provides the chart registry layout and the image mirror layout.
// A chart goes to <charts-to>/<chart name>:<chart version>, the layout that helm push writes.
// An image or a blueprint goes to the registries mirror of its upstream host, under its upstream path and tag.
// Two different artifacts must not have the same destination.

package inventory

import (
	"fmt"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Helpers
// =============================================================================

// checkDestinations returns an error when two different artifacts have the same destination.
// It ignores the digest of a destination, because a relocation tool writes by tag.
// Two artifacts with the same reference or the same digest are the same artifact.
// The reference of an HTTP chart is its repository URL. The chart name and version are in the destination.
// It skips a chart whose destination is its own location, because no tool copies that chart.
// A tag for that location and a tag for the upstream chart thus name one chart.
func checkDestinations(entries []Entry) error {
	artifacts := make(map[string]Entry)
	for _, e := range entries {
		if e.Destination == "" || isAtDestination(e) {
			continue
		}
		destination, _, _ := strings.Cut(e.Destination, "@")
		other, ok := artifacts[destination]
		if ok && other.Reference != e.Reference && (e.Digest == "" || other.Digest != e.Digest) {
			return collisionError(other, e, destination)
		}
		artifacts[destination] = e
	}
	return nil
}

// collisionError returns the error for two artifacts that have the same destination.
// A registries entry moves no chart, so a collision with a chart gets its own advice.
func collisionError(a, b Entry, destination string) error {
	first, second := a.Reference, b.Reference
	advice := "Give one upstream registry a registries entry with a different path."
	switch {
	case a.Kind == KindChart && b.Kind == KindChart:
		first, second = a.Upstream(), b.Upstream()
		advice = "Use one chart repository for both charts, or give one chart a different version."
	case a.Kind == KindChart || b.Kind == KindChart:
		first, second = a.Upstream(), b.Upstream()
		advice = "Give --charts-to a path that no registries entry uses."
	}
	return werror.New(fmt.Sprintf("Artifacts %s and %s have the same destination %s.", first, second, destination), advice, nil)
}

// destinationFor returns the destination of e. A chart with an exact version goes under chartsTo.
// An image or a blueprint with a mirror for its host goes to that mirror.
// An image or a blueprint already on its mirror host has no destination. Every other entry has no destination.
func destinationFor(e Entry, chartsTo string, mirrors config.Mirrors) string {
	switch e.Kind {
	case KindChart:
		registry := normalizeRegistry(chartsTo)
		if registry == "" || e.Transport == TransportGit || !isExactVersion(e.Version) {
			return ""
		}
		return registry + "/" + e.Name + ":" + e.Version
	case KindImage, KindBlueprint:
		host, path, _ := strings.Cut(e.Reference, "/")
		mirror, ok := mirrors.For(host)
		if !ok {
			return ""
		}
		dest := mirror.Location + "/" + path
		if e.Version != "" {
			dest += ":" + e.Version
		}
		if e.Digest != "" {
			dest += "@" + e.Digest
		}
		return dest
	}
	return ""
}

// isAtDestination reports whether e is an OCI chart that is already at its destination.
func isAtDestination(e Entry) bool {
	return e.Kind == KindChart && e.Transport == TransportOCI && e.Destination == e.Reference+":"+e.Version
}

// normalizeRegistry removes an oci:// prefix and a trailing slash from registry.
func normalizeRegistry(registry string) string {
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(registry), "oci://"), "/")
}

// isUnderRegistry reports whether the OCI repository of e is in registry.
func isUnderRegistry(e Entry, registry string) bool {
	return registry != "" && e.Transport == TransportOCI && strings.HasPrefix(e.Reference, registry+"/")
}
