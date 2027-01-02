package airgap_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/composer/airgap"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestChooseArchitecture(t *testing.T) {
	// cluster returns context values with the control plane pool and the worker pool.
	cluster := func(controlPlanes, workers map[string]any) map[string]any {
		return map[string]any{"cluster": map[string]any{"controlplanes": controlPlanes, "workers": workers}}
	}
	nodes := func(nodes ...map[string]any) map[string]any {
		named := make(map[string]any)
		for i, node := range nodes {
			named["node-"+string(rune('a'+i))] = node
		}
		return map[string]any{"nodes": named}
	}
	// pools returns context values with one pool in cluster.pools.
	pools := func(pool map[string]any) map[string]any {
		return map[string]any{"cluster": map[string]any{"pools": map[string]any{"extra": pool}}}
	}
	fixed := map[string]any{"enabled": false}
	// colima returns the values of a workstation with workstation.arch from the host, and a VM type.
	colima := func(runtime, vm string) map[string]any {
		return map[string]any{
			"workstation": map[string]any{"runtime": runtime, "arch": "arm64"}, "vm": map[string]any{"arch": vm},
		}
	}
	arm := map[string]any{"arch": "arm64"}
	board := map[string]any{"board": "rpi_5"}
	plain := map[string]any{"node": "192.0.2.10"}

	for name, tc := range map[string]struct {
		flag     string
		platform string
		values   map[string]any
		host     string
		want     string
		reason   string
	}{
		"VSphere": {platform: "vsphere", host: "arm64", want: "amd64", reason: "default of the platform vsphere"},
		"HyperV":  {platform: "hyperv", host: "arm64", want: "amd64", reason: "default of the platform hyperv"},
		"Nutanix": {platform: "nutanix", host: "arm64", want: "amd64", reason: "default of the platform nutanix"},
		"AWS":     {platform: "aws", host: "arm64", want: "amd64", reason: "default of the platform aws"},
		"Azure":   {platform: "azure", host: "arm64", want: "amd64", reason: "default of the platform azure"},
		"GCP":     {platform: "gcp", host: "arm64", want: "amd64", reason: "default of the platform gcp"},
		"Metal":   {platform: "metal", host: "arm64", want: "amd64", reason: "default of the platform metal"},
		"MetalWithABoardOnEachNode": {
			platform: "metal", values: cluster(nodes(board), nil), host: "amd64", want: "arm64", reason: "cluster nodes",
		},
		"MetalWithABoardOnThePool": {
			platform: "metal", values: cluster(board, nil), host: "amd64", want: "arm64", reason: "cluster nodes",
		},
		"MetalWithABoardOnOneNode": {
			platform: "metal", values: cluster(nodes(plain), nodes(board)), want: "all", reason: "amd64 and arm64 nodes",
		},
		"MetalWithAnArchOnThePool": {
			platform: "metal", values: cluster(arm, nil), want: "arm64", reason: "cluster nodes",
		},
		"ABoardOnAnotherPlatformHasNoEffect": {
			platform: "vsphere", values: cluster(nodes(board), nil), want: "amd64", reason: "default of the platform",
		},
		"AMetalWorkerWithABoardOnAnotherPlatform": {
			platform: "vsphere", want: "all", reason: "amd64 and arm64 nodes",
			values: cluster(nil, nodes(map[string]any{"platform": "metal", "board": "rpi_5"})),
		},
		"AWorkerCountAsTextAddsWorkers": {
			platform: "proxmox", want: "all", reason: "amd64 and arm64 nodes",
			values: cluster(arm, map[string]any{"count": "2"}),
		},
		"Proxmox": {platform: "proxmox", host: "arm64", want: "amd64", reason: "default of the platform proxmox"},
		"ProxmoxWithAnArch": {
			platform: "proxmox", values: map[string]any{"proxmox": arm}, host: "amd64",
			want: "arm64", reason: "proxmox.arch",
		},
		"Hetzner": {platform: "hetzner", host: "arm64", want: "amd64", reason: "default of the platform hetzner"},
		"HetznerWithArmServers": {
			platform: "hetzner", want: "arm64", reason: "cluster nodes",
			values: cluster(map[string]any{"instance_type": "cax21"}, map[string]any{"instance_type": "cax31"}),
		},
		"HetznerWithTheDefaultWorker": {
			platform: "hetzner", want: "all", reason: "amd64 and arm64 nodes",
			values: cluster(map[string]any{"instance_type": "cax21"}, nil),
		},
		"HetznerWithNoWorker": {
			platform: "hetzner", want: "arm64", reason: "cluster nodes",
			values: cluster(map[string]any{"instance_type": "cax21"}, map[string]any{"count": 0}),
		},
		"DockerOnArm": {platform: "docker", host: "arm64", want: "arm64", reason: "this machine"},
		"IncusOnAMD":  {platform: "incus", host: "amd64", want: "amd64", reason: "this machine"},
		"DockerWithAWorkstation": {
			platform: "docker", values: map[string]any{"workstation": arm}, host: "amd64",
			want: "arm64", reason: "workstation.arch",
		},
		"IncusWithAWorkstation": {
			platform: "incus", values: map[string]any{"workstation": arm}, host: "amd64",
			want: "arm64", reason: "workstation.arch",
		},
		"ColimaWithAnAMDVM": {
			platform: "docker", values: colima("colima", "x86_64"), host: "arm64", want: "amd64", reason: "vm.arch",
		},
		"ColimaWithAnArmVM": {
			platform: "incus", values: colima("colima", "aarch64"), host: "arm64", want: "arm64", reason: "vm.arch",
		},
		"AnotherRuntimeIgnoresTheVMType": {
			platform: "docker", values: colima("docker-desktop", "x86_64"), want: "arm64", reason: "workstation.arch",
		},
		"APoolWithTheArmClass": {
			platform: "aws", values: pools(map[string]any{"class": "arm64", "count": 3}), want: "all",
		},
		"AnEmptyArmPoolThatScales": {
			platform: "azure", values: pools(map[string]any{"class": "arm64", "count": 0}), want: "all",
		},
		"AnEmptyArmPoolThatDoesNotScale": {
			platform: "aws", values: pools(map[string]any{"class": "arm64", "count": 0, "autoscaling": fixed}),
			want: "amd64", reason: "default of the platform aws",
		},
		"AnEmptySystemPool": {
			platform: "aws",
			values:   pools(map[string]any{"class": "system", "count": 0, "instance_types": []string{"m7g.large"}}),
			want:     "amd64", reason: "default of the platform aws",
		},
		"APoolWithAnotherClass": {
			platform: "gcp", values: pools(map[string]any{"class": "gpu", "count": 1}), want: "amd64",
		},
		"NoPlatform": {host: "arm64", want: "amd64", reason: "because it is the default"},
		"TheFlagWinsOverTheNodes": {
			flag: "amd64", platform: "metal", values: cluster(nodes(board), nil), want: "amd64", reason: "--arch",
		},
		"TheFlagSelectsAll": {flag: "all", platform: "metal", want: "all", reason: "--arch"},
	} {
		t.Run(name, func(t *testing.T) {
			// Given the values of a context and a machine that builds the bundle
			// When the CPU type is chosen
			choice, err := airgap.ChooseArchitecture(tc.flag, tc.platform, tc.values, tc.host)

			// Then it is the CPU type of the cluster, with the reason
			if err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
			if choice.Architecture != tc.want || !strings.Contains(choice.Reason, tc.reason) {
				t.Errorf("expected %s with a reason like %q, got %+v", tc.want, tc.reason, choice)
			}
		})
	}

	for name, tc := range map[string]struct {
		flag   string
		values map[string]any
		want   string
	}{
		"AnUnknownFlag":      {flag: "riscv64", want: `"riscv64" is not supported`},
		"AnUnknownArch":      {values: cluster(map[string]any{"arch": "s390x"}, nil), want: `"s390x" is not supported`},
		"NodesThatAreNoMaps": {values: cluster(map[string]any{"nodes": "three"}, nil), want: "failed to read the cluster"},
	} {
		t.Run("FailsFor"+name, func(t *testing.T) {
			// Given a CPU type that no bundle can have, or values that are not valid
			// When the CPU type is chosen
			_, err := airgap.ChooseArchitecture(tc.flag, "metal", tc.values, "amd64")

			// Then the error names the problem
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected an error with %q, got %v", tc.want, err)
			}
		})
	}
}

func TestChooseArchitecture_KeepsAPasswordOutOfTheError(t *testing.T) {
	// Given values that are not valid next to a password
	values := map[string]any{"proxmox": map[string]any{"arch": map[string]any{"a": 1}, "password": "hunter2"}}

	// When the CPU type is chosen
	_, err := airgap.ChooseArchitecture("", "proxmox", values, "amd64")

	// Then the error does not have the password
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("expected an error with no password, got %v", err)
	}
}

func TestChooseArchitecture_InstanceTypes(t *testing.T) {
	for instanceType, want := range map[string]string{
		"m7g.large": "all", "t4g.small": "all", "c7gn.xlarge": "all", "im4gn.large": "all", "a1.large": "all",
		"Standard_D4pds_v5": "all", "Standard_E4-2pds_v5": "all", "c4a-standard-4": "all", "t2a-standard-1": "all",
		"m7i.large": "amd64", "g4dn.xlarge": "amd64", "g6.xlarge": "amd64", "p5.48xlarge": "amd64",
		"Standard_D4s_v5": "amd64", "Standard_NP10s": "amd64", "c4-standard-4": "amd64", "t2d-standard-1": "amd64",
	} {
		// Given a general pool with one instance type
		values := map[string]any{"cluster": map[string]any{"pools": map[string]any{
			"general": map[string]any{"class": "general", "count": 1, "instance_types": []string{instanceType}},
		}}}

		// When the CPU type is chosen
		choice, err := airgap.ChooseArchitecture("", "aws", values, "amd64")

		// Then an Arm instance type adds arm64
		if err != nil || choice.Architecture != want {
			t.Errorf("expected %s for %s, got %+v, %v", want, instanceType, choice, err)
		}
	}
}

func TestChoice_Architectures(t *testing.T) {
	for architecture, want := range map[string][]string{
		"amd64": {"amd64"}, "arm64": {"arm64"}, airgap.ArchitectureAll: {"amd64", "arm64"},
	} {
		// Given a choice
		choice := airgap.Choice{Architecture: architecture}

		// When its CPU types are listed
		got := choice.Architectures()

		// Then the list has each CPU type of the cluster
		if !slices.Equal(got, want) {
			t.Errorf("expected %v for %s, got %v", want, architecture, got)
		}
	}
}
