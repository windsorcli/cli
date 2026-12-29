package airgap_test

import (
	"testing"
)

// =============================================================================
// Test Setup
// =============================================================================

// setNodes makes the configuration of s return nodes for the paths under cluster.
func (s *site) setNodes(nodes map[string]any) {
	s.handler.GetFunc = func(path string) any { return nodes[path] }
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBuilder_Architecture(t *testing.T) {
	pool := func(class string) map[string]any { return map[string]any{"class": class} }
	for name, tc := range map[string]struct {
		values map[string]string
		nodes  map[string]any
		host   string
		flag   string
		want   string
	}{
		"UsesAmd64ForVsphere": {
			values: map[string]string{"platform": "vsphere"}, host: "arm64", want: "amd64 (default for vsphere)",
		},
		"UsesAmd64WithNoPlatform": {host: "arm64", want: "amd64 (default)"},
		"UsesTheHostForDocker": {
			values: map[string]string{"platform": "docker"}, host: "arm64", want: "arm64 (the CPU of this machine)",
		},
		"UsesTheHostForIncus": {
			values: map[string]string{"platform": "incus"}, host: "amd64", want: "amd64 (the CPU of this machine)",
		},
		"PrefersTheWorkstationToTheHost": {
			values: map[string]string{"platform": "docker", "workstation.arch": "amd64"}, host: "arm64",
			want: "amd64 (from workstation.arch)",
		},
		"IgnoresTheWorkstationForARemoteCluster": {
			values: map[string]string{"platform": "vsphere", "workstation.arch": "arm64"}, host: "arm64",
			want: "amd64 (default for vsphere)",
		},
		"ReadsTheArchitectureOfThePlatform": {
			values: map[string]string{"platform": "proxmox", "proxmox.arch": "arm64"}, want: "arm64 (from proxmox.arch)",
		},
		"PrefersTheFlag": {
			values: map[string]string{"platform": "proxmox", "proxmox.arch": "arm64"}, flag: "all",
			want: "all (from --arch)",
		},
		"ReadsTheBoardOfAMetalPool": {
			values: map[string]string{"platform": "metal"},
			nodes: map[string]any{
				"cluster.controlplanes": map[string]any{"count": 1, "board": "rpi_5"},
				"cluster.workers":       map[string]any{"count": 0},
			},
			want: "arm64 (from the nodes of the cluster)",
		},
		"MixesABoardWithPlainMetalNodes": {
			values: map[string]string{"platform": "metal"},
			nodes: map[string]any{"cluster.workers": map[string]any{"nodes": map[string]any{
				"one": map[string]any{"board": "rpi_5"}, "two": map[string]any{},
			}}},
			want: "all (the cluster has amd64 and arm64 nodes)",
		},
		"ReadsTheServerTypesOfHetzner": {
			values: map[string]string{"platform": "hetzner"},
			nodes: map[string]any{
				"cluster.controlplanes": map[string]any{"count": 3, "instance_type": "cax21"},
				"cluster.workers":       map[string]any{"count": 0, "instance_type": "cpx31"},
			},
			want: "arm64 (from the nodes of the cluster)",
		},
		"MixesTheServerTypesOfHetzner": {
			values: map[string]string{"platform": "hetzner"},
			nodes: map[string]any{
				"cluster.controlplanes": map[string]any{"count": 3, "instance_type": "cax21"},
				"cluster.workers":       map[string]any{"count": 2, "instance_type": "cpx31"},
			},
			want: "all (the cluster has amd64 and arm64 nodes)",
		},
		"CountsTheSystemPoolOfACloudCluster": {
			values: map[string]string{"platform": "aws"},
			nodes:  map[string]any{"cluster.pools": map[string]any{"main": pool("arm64")}},
			want:   "all (the cluster has amd64 and arm64 nodes)",
		},
		"ReadsTheClassOfAnAWSSystemPool": {
			values: map[string]string{"platform": "aws"},
			nodes:  map[string]any{"cluster.pools": map[string]any{"system": pool("arm64"), "main": pool("arm64")}},
			want:   "arm64 (from the nodes of the cluster)",
		},
		"MixesMetalWorkersWithTheNodesOfThePlatform": {
			values: map[string]string{"platform": "proxmox"},
			nodes: map[string]any{"cluster.workers": map[string]any{
				"platform": "metal", "board": "rpi_5", "nodes": map[string]any{"one": map[string]any{}},
			}},
			want: "all (the cluster has amd64 and arm64 nodes)",
		},
		"ReadsNoBoardOfANodeThatIsNotMetal": {
			values: map[string]string{"platform": "metal"},
			nodes: map[string]any{"cluster.workers": map[string]any{
				"board": "rpi_5", "nodes": map[string]any{
					"one": map[string]any{"platform": "proxmox"}, "two": map[string]any{"platform": "metal"},
				},
			}},
			want: "arm64 (from the nodes of the cluster)",
		},
		"MixesTheClassesOfCloudPools": {
			values: map[string]string{"platform": "azure"},
			nodes:  map[string]any{"cluster.pools": map[string]any{"main": pool("general"), "small": pool("arm64")}},
			want:   "all (the cluster has amd64 and arm64 nodes)",
		},
		"UsesAmd64ForCloudPoolsWithNoArm64Class": {
			values: map[string]string{"platform": "gcp"},
			nodes:  map[string]any{"cluster.pools": map[string]any{"main": pool("general")}},
			want:   "amd64 (default for gcp)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given the platform and the nodes of a context
			s := newSite(t)
			s.values, s.builder.HostArch, s.options.Arch = tc.values, tc.host, tc.flag
			s.setNodes(tc.nodes)

			// When the builder chooses the architecture
			got, err := s.builder.Architecture(s.options)

			// Then it has the name and the reason
			if err != nil || got.String() != tc.want {
				t.Errorf("Expected %s, got %s and %v", tc.want, got, err)
			}
		})
	}

	t.Run("RefusesAnUnknownFlagValue", func(t *testing.T) {
		// Given a value that is not an architecture
		s := newSite(t)
		s.options.Arch = "riscv64"

		// When the builder chooses the architecture
		_, err := s.builder.Architecture(s.options)

		// Then the error names the value, and the remedy names the valid ones
		expectError(t, err, "riscv64")
		expectRemedy(t, err, "amd64, arm64 or all")
	})
}
