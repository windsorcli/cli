package config_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Public Methods
// =============================================================================

// TestSaveConfig checks full writes, patches and when nothing is written.
func TestSaveConfig(t *testing.T) {
	t.Run("WritesANewValuesFileAndRootFile", func(t *testing.T) {
		// Given values in a non-dev context
		f := newFixture(t)
		_ = f.handler.SetContext("prod")
		_ = f.handler.Set("platform", "aws")
		_ = f.handler.Set("dns.domain", "example.com")

		// When config is saved
		if err := f.handler.SaveConfig(); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}

		// Then values.yaml holds the values and a root windsor.yaml is created
		want := map[string]any{"platform": "aws", "dns": map[string]any{"domain": "example.com"}}
		if got := f.readYAML(t, "contexts/prod/values.yaml"); !reflect.DeepEqual(got, want) {
			t.Errorf("expected %v, got %v", want, got)
		}
		if got := f.read(t, "windsor.yaml"); got != "version: v1alpha2\n" {
			t.Errorf("unexpected root file %q", got)
		}
	})

	t.Run("WritesHeaderKeysFirstInFieldOrder", func(t *testing.T) {
		// Given header and blueprint keys set in a non-dev context, at two levels
		f := newFixture(t)
		_ = f.handler.SetContext("prod")
		_ = f.handler.Set("addons.enabled", true)
		_ = f.handler.Set("aws.zone", "a")
		_ = f.handler.Set("aws.region", "us-east-1")
		_ = f.handler.Set("aws.profile", "dev")
		_ = f.handler.Set("platform", "aws")
		_ = f.handler.Set("id", "abc")

		// When config is saved
		if err := f.handler.SaveConfig(); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}

		// Then header keys come in field order, and the other keys follow in alphabetical order
		want := "id: abc\nplatform: aws\naws:\n  profile: dev\n  region: us-east-1\n  zone: a\naddons:\n  enabled: true\n"
		if got := f.read(t, "contexts/prod/values.yaml"); got != want {
			t.Errorf("expected\n%s\ngot\n%s", want, got)
		}
	})

	t.Run("OrdersTheFieldsOfEachNamedEntry", func(t *testing.T) {
		// Given a 1Password vault whose fields are set out of order
		f := newFixture(t)
		_ = f.handler.SetContext("prod")
		_ = f.handler.Set("secrets.onepassword.vaults.main.url", "my.1password.com")
		_ = f.handler.Set("secrets.onepassword.vaults.main.name", "Main")
		_ = f.handler.Set("secrets.onepassword.vaults.main.id", "v1")

		// When config is saved
		_ = f.handler.SaveConfig()

		// Then the vault fields come in field order
		want := "secrets:\n  onepassword:\n    vaults:\n      main:\n        id: v1\n        name: Main\n        url: my.1password.com\n"
		if got := f.read(t, "contexts/prod/values.yaml"); got != want {
			t.Errorf("expected\n%s\ngot\n%s", want, got)
		}
	})

	t.Run("KeepsAnExistingRootFile", func(t *testing.T) {
		// Given an existing root windsor.yaml
		f := newFixture(t)
		f.write(t, "windsor.yaml", "version: v1alpha2\n")
		_ = f.handler.Set("id", "abc")

		// When config is saved
		_ = f.handler.SaveConfig()

		// Then the root file is unchanged
		if got := f.read(t, "windsor.yaml"); got != "version: v1alpha2\n" {
			t.Errorf("unexpected root file %q", got)
		}
	})

	t.Run("SkipsTheRootFileInGlobalMode", func(t *testing.T) {
		// Given a shell in global mode
		f := newFixture(t)
		f.shell.IsGlobalFunc = func() bool { return true }
		_ = f.handler.Set("id", "abc")

		// When config is saved
		_ = f.handler.SaveConfig()

		// Then no root file is created
		if f.exists("windsor.yaml") {
			t.Error("expected no root file")
		}
	})

	t.Run("RoutesManagedKeysAwayFromValuesInDevMode", func(t *testing.T) {
		// Given workstation, platform, and network values in the local context
		f := newFixture(t)
		_ = f.handler.Set("workstation.runtime", "colima")
		_ = f.handler.Set("platform", "docker")
		_ = f.handler.Set("network.cidr_block", "10.5.0.0/16")
		_ = f.handler.Set("id", "abc")

		// When config is saved
		_ = f.handler.SaveConfig()

		// Then values.yaml keeps only network and id
		want := map[string]any{"id": "abc", "network": map[string]any{"cidr_block": "10.5.0.0/16"}}
		if got := f.readYAML(t, "contexts/local/values.yaml"); !reflect.DeepEqual(got, want) {
			t.Errorf("expected %v, got %v", want, got)
		}
	})

	t.Run("LeavesAnExistingFileWithoutOverwrite", func(t *testing.T) {
		// Given an existing values.yaml
		f := newFixture(t)
		f.write(t, "contexts/local/values.yaml", "id: old\n")
		_ = f.handler.Set("id", "new")

		// When config is saved without overwrite
		_ = f.handler.SaveConfig()

		// Then the file is unchanged
		if got := f.read(t, "contexts/local/values.yaml"); got != "id: old\n" {
			t.Errorf("expected unchanged file, got %q", got)
		}
	})

	t.Run("PatchesOnlySetPathsAndKeepsComments", func(t *testing.T) {
		// Given an existing values.yaml with comments and other keys
		f := newFixture(t)
		f.write(t, "contexts/local/values.yaml", "# operator notes\nid: old\ndns:\n  # resolver\n  domain: test\n  enabled: true\nextra: kept\n")
		f.load(t)
		_ = f.handler.Set("dns.domain", "example.com")

		// When config is saved with overwrite
		if err := f.handler.SaveConfig(true); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}

		// Then only the set path changes and comments survive
		got := f.read(t, "contexts/local/values.yaml")
		for _, want := range []string{"# operator notes", "# resolver", "id: old", "domain: example.com", "enabled: true", "extra: kept"} {
			if !strings.Contains(got, want) {
				t.Errorf("expected %q in %q", want, got)
			}
		}
	})

	t.Run("KeepsTheOrderOfAnExistingFile", func(t *testing.T) {
		// Given an existing values.yaml with blueprint keys before the header keys
		f := newFixture(t)
		f.write(t, "contexts/local/values.yaml", "extra: kept\nplatform: docker\nid: old\n")
		f.load(t)
		_ = f.handler.Set("id", "new")

		// When config is saved with overwrite
		_ = f.handler.SaveConfig(true)

		// Then the keys keep their existing order
		if got := f.read(t, "contexts/local/values.yaml"); got != "extra: kept\nplatform: docker\nid: new\n" {
			t.Errorf("expected the existing order, got %q", got)
		}
	})

	t.Run("DeletesATopLevelKeySetToNil", func(t *testing.T) {
		// Given an existing values.yaml with two keys
		f := newFixture(t)
		f.write(t, "contexts/local/values.yaml", "id: abc\nextra: gone\n")
		f.load(t)
		_ = f.handler.Set("extra", nil)

		// When config is saved with overwrite
		_ = f.handler.SaveConfig(true)

		// Then the key is removed
		if got := f.readYAML(t, "contexts/local/values.yaml"); !reflect.DeepEqual(got, map[string]any{"id": "abc"}) {
			t.Errorf("unexpected values %v", got)
		}
	})

	t.Run("SavesAValueConvertedAgainAfterASchemaLoads", func(t *testing.T) {
		// Given a string value saved before a schema typed its path
		f := newFixture(t)
		f.write(t, "contexts/local/values.yaml", "id: abc\n")
		_ = f.handler.Set("version", "1.30")
		_ = f.handler.SaveConfig(true)

		// When a schema loads and config is saved again with overwrite
		f.loadSchema(t, "  version:\n    type: string\n")
		_ = f.handler.SaveConfig(true)

		// Then values.yaml holds the original string
		if got := f.readYAML(t, "contexts/local/values.yaml")["version"]; got != "1.30" {
			t.Errorf("expected \"1.30\", got %#v", got)
		}
	})

	t.Run("ClearsPendingSetsAfterAWrite", func(t *testing.T) {
		// Given a saved Set followed by a manual edit
		f := newFixture(t)
		f.write(t, "contexts/local/values.yaml", "id: abc\n")
		_ = f.handler.Set("id", "def")
		_ = f.handler.SaveConfig(true)
		f.write(t, "contexts/local/values.yaml", "id: manual\n")

		// When config is saved again with overwrite
		_ = f.handler.SaveConfig(true)

		// Then the manual edit is kept
		if got := f.read(t, "contexts/local/values.yaml"); got != "id: manual\n" {
			t.Errorf("expected manual edit kept, got %q", got)
		}
	})

	t.Run("RewritesAnUnparsableFileWhole", func(t *testing.T) {
		// Given a values.yaml that is not a mapping
		f := newFixture(t)
		f.write(t, "contexts/local/values.yaml", "- a\n- b\n")
		_ = f.handler.Set("id", "abc")

		// When config is saved with overwrite
		_ = f.handler.SaveConfig(true)

		// Then the file holds the full values
		if got := f.readYAML(t, "contexts/local/values.yaml"); !reflect.DeepEqual(got, map[string]any{"id": "abc"}) {
			t.Errorf("unexpected values %v", got)
		}
	})

	t.Run("WritesNothingForEmptyData", func(t *testing.T) {
		// Given a handler with no values
		f := newFixture(t)

		// When config is saved
		err := f.handler.SaveConfig()

		// Then no values file is written
		if err != nil || f.exists("contexts/local/values.yaml") {
			t.Errorf("expected no values file, got err=%v", err)
		}
	})

	t.Run("ReturnsAnErrorWhenTheProjectRootFails", func(t *testing.T) {
		// Given a shell that cannot find the project root
		t.Setenv("WINDSOR_CONTEXT", "")
		sh := shell.NewMockShell()
		sh.GetProjectRootFunc = func() (string, error) { return "", errors.New("no root") }
		handler := config.NewConfigHandler(sh)

		// When config and workstation state are saved
		err1 := handler.SaveConfig()
		err2 := handler.SaveWorkstationState()

		// Then both return errors
		if err1 == nil || err2 == nil {
			t.Errorf("expected errors, got %v and %v", err1, err2)
		}
	})
}

// TestSaveWorkstationState checks which keys reach workstation.yaml.
func TestSaveWorkstationState(t *testing.T) {
	t.Run("WritesManagedKeysInDevMode", func(t *testing.T) {
		// Given workstation, platform, and network values in the local context
		f := newFixture(t)
		_ = f.handler.Set("workstation.runtime", "colima")
		_ = f.handler.Set("platform", "docker")
		_ = f.handler.Set("network.cidr_block", "10.5.0.0/16")
		_ = f.handler.Set("network.loadbalancer_ips.start", "10.5.1.1")
		_ = f.handler.Set("id", "abc")

		// When workstation state is saved
		if err := f.handler.SaveWorkstationState(); err != nil {
			t.Fatalf("SaveWorkstationState: %v", err)
		}

		// Then the file holds the workstation map, platform, and only the network CIDR
		want := map[string]any{
			"workstation": map[string]any{"runtime": "colima"},
			"platform":    "docker",
			"network":     map[string]any{"cidr_block": "10.5.0.0/16"},
		}
		if got := f.readYAML(t, ".windsor/contexts/local/workstation.yaml"); !reflect.DeepEqual(got, want) {
			t.Errorf("expected %v, got %v", want, got)
		}
	})

	t.Run("WritesOnlyTheWorkstationMapOutsideDevMode", func(t *testing.T) {
		// Given workstation and platform values in a non-dev context with no runtime
		f := newFixture(t)
		_ = f.handler.SetContext("prod")
		_ = f.handler.Set("workstation.arch", "arm64")
		_ = f.handler.Set("platform", "aws")

		// When workstation state is saved
		_ = f.handler.SaveWorkstationState()

		// Then platform stays out of workstation state
		want := map[string]any{"workstation": map[string]any{"arch": "arm64"}}
		if got := f.readYAML(t, ".windsor/contexts/prod/workstation.yaml"); !reflect.DeepEqual(got, want) {
			t.Errorf("expected %v, got %v", want, got)
		}
	})

	t.Run("KeepsPlatformWhenAWorkstationRuntimeIsSet", func(t *testing.T) {
		// Given a non-dev context with a workstation runtime
		f := newFixture(t)
		_ = f.handler.SetContext("prod")
		_ = f.handler.Set("workstation.runtime", "docker-desktop")
		_ = f.handler.Set("platform", "docker")

		// When workstation state is saved
		_ = f.handler.SaveWorkstationState()

		// Then platform is written to workstation state
		if got := f.readYAML(t, ".windsor/contexts/prod/workstation.yaml")["platform"]; got != "docker" {
			t.Errorf("expected platform docker, got %v", got)
		}
	})

	t.Run("RemovesTheFileWhenNothingIsManaged", func(t *testing.T) {
		// Given an existing workstation state and no managed values
		f := newFixture(t)
		f.write(t, ".windsor/contexts/local/workstation.yaml", "workstation:\n  runtime: colima\n")
		_ = f.handler.Set("id", "abc")

		// When workstation state is saved
		_ = f.handler.SaveWorkstationState()

		// Then the file is removed
		if f.exists(".windsor/contexts/local/workstation.yaml") {
			t.Error("expected workstation state removed")
		}
	})
}

// TestSetDefault checks that defaults only fill gaps.
func TestSetDefault(t *testing.T) {
	t.Run("FillsOnlyMissingValues", func(t *testing.T) {
		// Given a handler with a platform already set
		f := newFixture(t)
		_ = f.handler.Set("platform", "docker")

		// When a default with platform and id is applied
		if err := f.handler.SetDefault(cliconfig.Context{ID: "abc", Platform: "none"}); err != nil {
			t.Fatalf("SetDefault: %v", err)
		}

		// Then the existing platform wins and the id is filled in
		if f.handler.GetString("platform") != "docker" || f.handler.GetString("id") != "abc" {
			t.Errorf("unexpected values platform=%q id=%q", f.handler.GetString("platform"), f.handler.GetString("id"))
		}
	})

	t.Run("AppliesThePackageDefaults", func(t *testing.T) {
		// Given an empty handler
		f := newFixture(t)

		// When the non-dev default is applied
		_ = f.handler.SetDefault(config.DefaultConfig)

		// Then the platform is none
		if got := f.handler.GetString("platform"); got != "none" {
			t.Errorf("expected platform none, got %q", got)
		}
	})
}

// TestGetHeader checks the header decode.
func TestGetHeader(t *testing.T) {
	t.Run("ReturnsHeaderFieldsAndDropsTheRest", func(t *testing.T) {
		// Given header and blueprint values
		f := newFixture(t)
		_ = f.handler.LoadConfigString("platform: docker\ndns:\n  domain: test\ncustom: dropped\n")

		// When the header is read
		got := f.handler.GetHeader()

		// Then header fields are set
		if got.Platform != "docker" || got.DNS == nil || got.DNS.Domain == nil || *got.DNS.Domain != "test" {
			t.Errorf("unexpected header %+v", got)
		}
	})

	t.Run("ReadsNamedEntries", func(t *testing.T) {
		// Given a docker registry with a host port
		f := newFixture(t)
		_ = f.handler.LoadConfigString("docker:\n  registries:\n    registry.test:\n      hostport: 5001\n")

		// When the header is read
		got := f.handler.GetHeader()

		// Then the registry entry carries its host port
		registry := got.Docker.Registries["registry.test"]
		if registry.HostPort == nil || *registry.HostPort != 5001 {
			t.Errorf("expected hostport 5001, got %+v", registry)
		}
	})

	t.Run("ReturnsAnEmptyHeaderForATypeMismatch", func(t *testing.T) {
		// Given a value that cannot decode into its header field
		f := newFixture(t)
		_ = f.handler.LoadConfigString("dns: not-a-map\n")

		// When the header is read
		got := f.handler.GetHeader()

		// Then an empty header is returned
		if !reflect.DeepEqual(got, &cliconfig.Context{}) {
			t.Errorf("expected empty header, got %+v", got)
		}
	})
}

// TestIsNewContext checks which sources make a context exist.
func TestIsNewContext(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{"TrueWhenNoSourceHoldsTheContext", map[string]string{}, true},
		{"TrueWhenRootFileHasOnlyOtherContexts", map[string]string{"windsor.yaml": "version: v1alpha1\ncontexts:\n  other:\n    platform: aws\n"}, true},
		{"FalseWhenValuesFileExists", map[string]string{"contexts/prod/values.yaml": "platform: aws\n"}, false},
		{"FalseWhenContextFileExists", map[string]string{"contexts/prod/windsor.yaml": "platform: aws\n"}, false},
		{"FalseWhenRootFileHasTheContext", map[string]string{"windsor.yaml": "version: v1alpha1\ncontexts:\n  prod:\n    platform: aws\n"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given a project with the listed config files
			f := newFixture(t)
			for path, content := range tc.files {
				f.write(t, path, content)
			}
			_ = f.handler.SetContext("prod")

			// When the handler is asked whether the context is new
			got, err := f.handler.IsNewContext()

			// Then the answer follows the files
			if err != nil {
				t.Fatalf("IsNewContext: %v", err)
			}
			if got != tc.want {
				t.Errorf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

// TestSaveConfig_RootEnvironment checks that root environment entries aren't copied into
// values.yaml.
func TestSaveConfig_RootEnvironment(t *testing.T) {
	t.Run("OmitsRootEnvironmentFromANewValuesFile", func(t *testing.T) {
		// Given a root environment, a context override of one key, and a Set of another
		f := newFixture(t)
		f.write(t, "windsor.yaml", "version: v1alpha2\nenvironment:\n  ROOT_ONLY: a\n  OVERRIDDEN: b\n  SET_SAME: c\n")
		f.write(t, "contexts/local/values.yaml", "environment:\n  OVERRIDDEN: other\n")
		f.load(t)
		_ = f.handler.Set("environment.SET_SAME", "c")
		_ = f.handler.SetContext("prod")

		// When a new context saves its full config
		if err := f.handler.SaveConfig(); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}

		// Then values.yaml keeps the explicit and differing entries, and omits the root-only one
		got := f.readYAML(t, "contexts/prod/values.yaml")
		env, _ := got["environment"].(map[string]any)
		if _, ok := env["ROOT_ONLY"]; ok {
			t.Errorf("expected ROOT_ONLY to stay out of values.yaml, got %v", got)
		}
		if env["OVERRIDDEN"] != "other" || env["SET_SAME"] != "c" {
			t.Errorf("expected the context entries to persist, got %v", got)
		}
	})
}
