package airgap

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// The architecture choice finds the CPU architecture of the cluster images in a bundle.
// It provides a default from the platform and the nodes of the context, and the reason for the default.
// Options.Arch replaces the default.
// A cluster with nodes of more than one architecture gets every platform of each image.

// =============================================================================
// Constants
// =============================================================================

// The values of Options.Arch. AllArchitectures copies every platform of each image.
const (
	amd64            = "amd64"
	arm64            = "arm64"
	AllArchitectures = "all"
)

// =============================================================================
// Types
// =============================================================================

// Architecture is the CPU architecture of the cluster images in a bundle, and the reason for it.
type Architecture struct {
	Name   string
	Reason string
}

// =============================================================================
// Public Methods
// =============================================================================

// String returns the name and the reason, such as "amd64 (default for vsphere)".
func (a Architecture) String() string {
	return a.Name + " (" + a.Reason + ")"
}

// Architecture returns the architecture that Build uses for options. The reason names the flag, the
// configuration value or the platform that it comes from. It fails when a value is not supported.
func (b *Builder) Architecture(options Options) (Architecture, error) {
	if options.Arch != "" {
		if !slices.Contains([]string{amd64, arm64, AllArchitectures}, options.Arch) {
			return Architecture{}, werror.New("the architecture "+options.Arch+" is not supported",
				"Use amd64, arm64 or all.", nil)
		}
		return Architecture{Name: options.Arch, Reason: "from --arch"}, nil
	}
	base, err := b.baseArchitecture()
	if err != nil {
		return Architecture{}, err
	}
	nodes := b.nodeArchitectures(base.Name)
	switch {
	case len(nodes) > 1:
		return Architecture{Name: AllArchitectures, Reason: "the cluster has amd64 and arm64 nodes"}, nil
	case len(nodes) == 1 && nodes[0] != base.Name:
		return Architecture{Name: nodes[0], Reason: "from the nodes of the cluster"}, nil
	}
	return base, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// baseArchitecture returns the architecture of a node whose own settings do not give one: the value of
// <platform>.arch, then the default of the platform. Only docker and incus read workstation.arch, because the
// configuration can hold the architecture of this machine there on every platform.
func (b *Builder) baseArchitecture() (Architecture, error) {
	handler := b.runtime.ConfigHandler
	platform := handler.GetString("platform")
	var keys []string
	switch platform {
	case "docker", "incus":
		keys = []string{platform + ".arch", "workstation.arch"}
	case "", "none":
	default:
		keys = []string{platform + ".arch"}
	}
	for _, key := range keys {
		switch value := handler.GetString(key); value {
		case "":
		case amd64, arm64:
			return Architecture{Name: value, Reason: "from " + key}, nil
		default:
			return Architecture{}, werror.New("the architecture "+value+" is not supported",
				"Set "+key+" to amd64 or arm64.", nil)
		}
	}
	switch platform {
	case "docker", "incus":
		if b.HostArch == arm64 {
			return Architecture{Name: arm64, Reason: "the CPU of this machine"}, nil
		}
		return Architecture{Name: amd64, Reason: "the CPU of this machine"}, nil
	case "", "none":
		return Architecture{Name: amd64, Reason: "default"}, nil
	}
	return Architecture{Name: amd64, Reason: "default for " + platform}, nil
}

// nodeArchitectures returns the architectures of the nodes of the cluster, sorted. A node whose settings
// do not give an architecture has base. A cloud cluster always has an amd64 system pool, which only aws lets a
// context replace. A cluster on another platform can have metal nodes, and its other nodes have base.
func (b *Builder) nodeArchitectures(base string) []string {
	handler := b.runtime.ConfigHandler
	found := make(map[string]bool)
	switch platform := handler.GetString("platform"); platform {
	case "hetzner":
		for _, name := range []string{"controlplanes", "workers"} {
			pool := asMap(handler.Get("cluster." + name))
			if isZero(pool["count"]) {
				continue
			}
			serverType, _ := pool["instance_type"].(string)
			found[either(strings.HasPrefix(serverType, "cax"), arm64, amd64)] = true
		}
	case "aws", "azure", "gcp":
		pools := asMap(handler.Get("cluster.pools"))
		if platform != "aws" || pools["system"] == nil {
			found[amd64] = true
		}
		for _, value := range pools {
			found[either(asMap(value)["class"] == arm64, arm64, amd64)] = true
		}
	default:
		if platform != "metal" {
			found[base] = true
		}
		for _, pool := range []string{"controlplanes", "workers"} {
			for _, board := range nodeBoards(asMap(handler.Get("cluster."+pool)), platform) {
				found[either(board != "", arm64, base)] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// =============================================================================
// Helpers
// =============================================================================

// nodeBoards returns the board of each metal node in pool, or an empty string for a node with none. The platform
// of a node is its own, then the platform of the pool, then platform. A pool that lists no nodes gives its own
// board once. It gives nothing when it has no count and no board.
func nodeBoards(pool map[string]any, platform string) []string {
	board, _ := pool["board"].(string)
	if own, _ := pool["platform"].(string); own != "" {
		platform = own
	}
	nodes := asMap(pool["nodes"])
	if len(nodes) == 0 {
		if platform != "metal" || board == "" && pool["count"] == nil || isZero(pool["count"]) {
			return nil
		}
		return []string{board}
	}
	var boards []string
	for _, value := range nodes {
		node := asMap(value)
		if own, _ := node["platform"].(string); either(own != "", own, platform) != "metal" {
			continue
		}
		own, _ := node["board"].(string)
		boards = append(boards, either(own != "", own, board))
	}
	return boards
}

// asMap returns value as a map, or nil when value is not a map.
func asMap(value any) map[string]any {
	result, _ := value.(map[string]any)
	return result
}

// isZero reports whether value is the number zero. A missing value is not zero.
func isZero(value any) bool {
	return value != nil && fmt.Sprint(value) == "0"
}

// either returns yes when condition is true, and no when it is false.
func either(condition bool, yes, no string) string {
	if condition {
		return yes
	}
	return no
}
