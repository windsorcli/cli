// The Choice is the CPU type of a bundle, with the reason for it.
// It provides the default CPU type of each platform, and the CPU types that the cluster nodes set.
// The machine that builds the bundle only matters for a cluster that runs on that machine.

package airgap

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// ArchitectureAll selects every CPU type, so each image keeps its complete index and its digest.
const ArchitectureAll = "all"

// The CPU types that a cluster node can have.
const (
	amd64 = "amd64"
	arm64 = "arm64"
)

// armInstanceType matches the instance types with an Arm CPU on AWS, Azure, and Google Cloud, such as m7g.large,
// Standard_D4pds_v5, and c4a-standard-4.
var armInstanceType = regexp.MustCompile(
	`^([a-z]+\d+g[a-z]*\.|a1\.|Standard_[A-Z]+[\d-]+[a-z]*p[a-z]*_|(t2a|c4a|n4a|a4x)-)`,
)

// =============================================================================
// Types
// =============================================================================

// Choice is the CPU type of a bundle. Architecture is amd64, arm64, or ArchitectureAll.
// Reason is a clause that starts with "because".
type Choice struct {
	Architecture string
	Reason       string
}

// clusterValues holds the context values that set a CPU type.
type clusterValues struct {
	Cluster struct {
		ControlPlanes nodePool             `yaml:"controlplanes"`
		Workers       nodePool             `yaml:"workers"`
		Pools         map[string]cloudPool `yaml:"pools"`
	} `yaml:"cluster"`
	Proxmox     machine `yaml:"proxmox"`
	VM          machine `yaml:"vm"`
	Workstation machine `yaml:"workstation"`
}

// machine holds the CPU type of a hypervisor, a workstation, or its VM. Only a workstation has a Runtime.
type machine struct {
	Arch    string `yaml:"arch"`
	Runtime string `yaml:"runtime"`
}

// cloudPool holds the values of one pool in cluster.pools, which a managed cluster has in place of workers.
// Count can be any type, because a context can set it as text.
type cloudPool struct {
	Class         string   `yaml:"class"`
	Count         any      `yaml:"count"`
	InstanceTypes []string `yaml:"instance_types"`
	Autoscaling   struct {
		Enabled *bool `yaml:"enabled"`
	} `yaml:"autoscaling"`
}

// node holds the values of one cluster node that set its CPU type.
type node struct {
	Arch     string `yaml:"arch"`
	Board    string `yaml:"board"`
	Platform string `yaml:"platform"`
}

// nodePool holds the same values for a group of nodes. A value of a node in Nodes wins.
// Count can be any type, because a context can set it as text.
type nodePool struct {
	Arch         string          `yaml:"arch"`
	Board        string          `yaml:"board"`
	Platform     string          `yaml:"platform"`
	Count        any             `yaml:"count"`
	InstanceType string          `yaml:"instance_type"`
	Nodes        map[string]node `yaml:"nodes"`
}

// =============================================================================
// Public Methods
// =============================================================================

// ChooseArchitecture returns the CPU type for a bundle. flag is the value of --arch, and it always wins.
// host is the CPU type of this machine, which only docker and incus use.
// A cluster with nodes of both types gets ArchitectureAll.
func ChooseArchitecture(flag, platform string, values map[string]any, host string) (Choice, error) {
	if flag != "" {
		if flag != ArchitectureAll && !isArchitecture(flag) {
			return Choice{}, unknownArchitecture(flag)
		}
		return Choice{Architecture: flag, Reason: "because --arch selects it"}, nil
	}
	parsed, err := readClusterValues(values)
	if err != nil {
		return Choice{}, err
	}
	choice := parsed.platformDefault(platform, host)
	found := parsed.nodeArchitectures(platform, choice.Architecture)
	for architecture := range found {
		if !isArchitecture(architecture) {
			return Choice{}, unknownArchitecture(architecture)
		}
		if architecture != choice.Architecture {
			choice = Choice{Architecture: architecture, Reason: "because the cluster nodes have that CPU type"}
		}
	}
	if len(found) > 1 {
		return Choice{Architecture: ArchitectureAll, Reason: "because the cluster has amd64 and arm64 nodes"}, nil
	}
	return choice, nil
}

// Architectures returns each CPU type of the cluster that the bundle is for.
func (c Choice) Architectures() []string {
	if c.Architecture == ArchitectureAll {
		return []string{amd64, arm64}
	}
	return []string{c.Architecture}
}

// =============================================================================
// Private Methods
// =============================================================================

// platformDefault returns the CPU type of a node that sets none.
func (v clusterValues) platformDefault(platform, host string) Choice {
	switch platform {
	case "proxmox":
		if v.Proxmox.Arch != "" {
			return Choice{Architecture: v.Proxmox.Arch, Reason: "because proxmox.arch selects it"}
		}
	case "docker", "incus":
		// Only Colima builds its VM from vm.arch. workstation.arch is then the host, unless the user set it.
		if v.Workstation.Runtime == "colima" && v.VM.Arch != "" {
			return Choice{Architecture: goArchitecture(v.VM.Arch), Reason: "because vm.arch selects it"}
		}
		if v.Workstation.Arch != "" {
			return Choice{Architecture: v.Workstation.Arch, Reason: "because workstation.arch selects it"}
		}
		return Choice{Architecture: host, Reason: "because this machine has that CPU type"}
	case "":
		return Choice{Architecture: amd64, Reason: "because it is the default"}
	}
	return Choice{Architecture: amd64, Reason: "because it is the default of the platform " + platform}
}

// nodeArchitectures returns the CPU types of the nodes. fallback is the type of a node that sets none.
// A cluster always has a control plane, but it has workers only when the context sets some.
// Hetzner is the exception, because its clusters get one worker by default. A pool in cluster.pools only adds
// arm64, because the system nodes of a managed cluster have the type of the platform.
func (v clusterValues) nodeArchitectures(platform, fallback string) map[string]bool {
	found := make(map[string]bool)
	workers := 0
	if platform == "hetzner" {
		workers = 1
	}
	v.Cluster.ControlPlanes.addArchitectures(found, platform, fallback, 1)
	v.Cluster.Workers.addArchitectures(found, platform, fallback, workers)
	for _, pool := range v.Cluster.Pools {
		if pool.canHaveNodes() && pool.isArm() {
			found[arm64] = true
		}
	}
	return found
}

// canHaveNodes reports whether p has nodes or can get some. The core blueprint scales each class but system by
// default, and its maximum is never 0, so a pool with the count 0 can still grow.
func (p cloudPool) canHaveNodes() bool {
	if count, err := strconv.Atoi(fmt.Sprint(p.Count)); err != nil || count > 0 {
		return true
	}
	if p.Autoscaling.Enabled != nil {
		return *p.Autoscaling.Enabled
	}
	return p.Class != "system"
}

// isArm reports whether p can have a node with an Arm CPU. A pool of any class can list Arm instance types.
func (p cloudPool) isArm() bool {
	return p.Class == arm64 || slices.ContainsFunc(p.InstanceTypes, armInstanceType.MatchString)
}

// addArchitectures adds the CPU type of each node of p to found. count is the size of a pool that sets no size.
// A pool can have more nodes than Nodes lists, and those have only the values of the pool.
func (p nodePool) addArchitectures(found map[string]bool, platform, fallback string, count int) {
	for _, n := range p.Nodes {
		found[p.architectureOf(n, platform, fallback)] = true
	}
	if len(p.Nodes) > 0 {
		count = len(p.Nodes)
	}
	if set, err := strconv.Atoi(fmt.Sprint(p.Count)); err == nil {
		count = set
	}
	if count > len(p.Nodes) {
		found[p.architectureOf(node{}, platform, fallback)] = true
	}
}

// architectureOf returns the CPU type of n. The order is the one that the core blueprint uses:
// the arch of the node, then a board, then the arch of the pool. Each supported board has an arm64 CPU.
func (p nodePool) architectureOf(n node, platform, fallback string) string {
	switch {
	case n.Arch != "":
		return n.Arch
	case firstOf(n.Platform, p.Platform, platform) == "metal" && firstOf(n.Board, p.Board) != "":
		return arm64
	case p.Arch != "":
		return p.Arch
	case platform == "hetzner" && strings.HasPrefix(p.InstanceType, "cax"):
		return arm64
	}
	return fallback
}

// =============================================================================
// Helpers
// =============================================================================

// readClusterValues reads the parts of the context values that set a CPU type.
// It leaves out the other values, because one of them can have a type that YAML cannot write.
// A YAML error quotes the lines around the problem, and one of them can be a password, so the error has no quote.
func readClusterValues(values map[string]any) (clusterValues, error) {
	var parsed clusterValues
	used := make(map[string]any)
	for _, key := range []string{"cluster", "proxmox", "vm", "workstation"} {
		if value, ok := values[key]; ok {
			used[key] = value
		}
	}
	data, err := yaml.Marshal(used)
	if err != nil {
		return parsed, werror.Wrap(err, "failed to read the cluster values of the context")
	}
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		problem := yaml.FormatError(err, false, false)
		return parsed, werror.Errorf("failed to read the cluster values of the context: %s", problem)
	}
	return parsed, nil
}

// goArchitecture returns the name that an image index has for a CPU type of Colima, such as amd64 for x86_64.
func goArchitecture(name string) string {
	switch name {
	case "x86_64":
		return amd64
	case "aarch64":
		return arm64
	}
	return name
}

// isArchitecture reports whether name is a CPU type that a bundle can have.
func isArchitecture(name string) bool {
	return name == amd64 || name == arm64
}

// unknownArchitecture returns the error for a CPU type that a bundle cannot have.
func unknownArchitecture(name string) error {
	return werror.New("The CPU type "+strconv.Quote(name)+" is not supported.", "Set --arch to amd64, arm64, or all.", nil)
}

// firstOf returns the first value that is not empty.
func firstOf(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
