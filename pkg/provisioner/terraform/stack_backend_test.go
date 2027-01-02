package terraform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	envvars "github.com/windsorcli/cli/pkg/runtime/env"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestTerraformStack_KubernetesNamespaceChange(t *testing.T) {
	// setup returns a stack on the kubernetes backend with namespace tfstate-moved, whose backend
	// pointer holds pointerJSON.
	setup := func(t *testing.T, pointerJSON string) *TerraformStack {
		t.Helper()
		mocks := setupWindsorStackMocks(t, &SetupOptions{ConfigStr: `
contexts:
  mock-context:
    terraform:
      backend:
        type: kubernetes
        kubernetes:
          namespace: tfstate-moved`})
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		mocks.Shims.ReadFile = func(path string) ([]byte, error) {
			if !strings.HasSuffix(path, "terraform.tfstate") {
				return nil, os.ErrNotExist
			}
			return []byte(pointerJSON), nil
		}
		return stack
	}

	t.Run("ReturnsThePointerNamespaceWhenItDiffers", func(t *testing.T) {
		// Given a pointer in namespace system-terraform
		stack := setup(t, `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform"}}}`)

		// When KubernetesNamespaceChange is called
		from, changed, err := stack.KubernetesNamespaceChange("hello")

		// Then it returns the pointer namespace
		if err != nil || !changed || from != "system-terraform" {
			t.Errorf("Expected system-terraform and a change, got %q, %v, %v", from, changed, err)
		}
	})

	t.Run("ReturnsNoChangeWhenThePointerNamesTheConfiguredNamespace", func(t *testing.T) {
		// Given a pointer in the configured namespace
		stack := setup(t, `{"backend":{"type":"kubernetes","config":{"namespace":"tfstate-moved"}}}`)

		// When KubernetesNamespaceChange is called
		_, changed, err := stack.KubernetesNamespaceChange("hello")

		// Then it returns no change
		if err != nil || changed {
			t.Errorf("Expected no change, got %v, %v", changed, err)
		}
	})
}

func TestTerraformStack_KubernetesLocationChange(t *testing.T) {
	// setup returns a stack whose backend type is backendType with namespace tfstate-moved, and
	// whose backend pointer holds pointerJSON.
	setup := func(t *testing.T, backendType, pointerJSON string) *TerraformStack {
		t.Helper()
		mocks := setupWindsorStackMocks(t, &SetupOptions{ConfigStr: `
contexts:
  mock-context:
    terraform:
      backend:
        type: ` + backendType + `
        kubernetes:
          namespace: tfstate-moved`})
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		mocks.Shims.ReadFile = func(path string) ([]byte, error) {
			if !strings.HasSuffix(path, "terraform.tfstate") {
				return nil, os.ErrNotExist
			}
			return []byte(pointerJSON), nil
		}
		return stack
	}

	t.Run("ReturnsThePointerLocationWhenTheNamespaceDiffers", func(t *testing.T) {
		// Given a pointer in namespace system-terraform
		stack := setup(t, "kubernetes", `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform","secret_suffix":"hello"}}}`)

		// When KubernetesLocationChange is called
		from, changed, err := stack.KubernetesLocationChange("hello")

		// Then it returns the pointer namespace and suffix
		want := KubernetesLocation{Namespace: "system-terraform", SecretSuffix: "hello"}
		if err != nil || !changed || from != want {
			t.Errorf("Expected %+v and a change, got %+v, %v, %v", want, from, changed, err)
		}
		if from.String() != "namespace system-terraform, secret suffix hello" {
			t.Errorf("Expected the location text, got %q", from.String())
		}
	})

	t.Run("ReturnsNoChangeWhenThePointerNamesTheConfiguredNamespace", func(t *testing.T) {
		// Given a pointer in the configured namespace
		stack := setup(t, "kubernetes", `{"backend":{"type":"kubernetes","config":{"namespace":"tfstate-moved","secret_suffix":"hello"}}}`)

		// When KubernetesLocationChange is called
		_, changed, err := stack.KubernetesLocationChange("hello")

		// Then it returns no change
		if err != nil || changed {
			t.Errorf("Expected no change, got %v, %v", changed, err)
		}
	})

	t.Run("ReturnsNoChangeForALocalPointer", func(t *testing.T) {
		// Given a pointer to the local backend
		stack := setup(t, "kubernetes", `{"backend":{"type":"local","config":{"path":"/state/hello.tfstate"}}}`)

		// When KubernetesLocationChange is called
		_, changed, err := stack.KubernetesLocationChange("hello")

		// Then it returns no change
		if err != nil || changed {
			t.Errorf("Expected no change, got %v, %v", changed, err)
		}
	})

	t.Run("ReturnsNoChangeWhenTheConfiguredBackendIsNotKubernetes", func(t *testing.T) {
		// Given the local backend configured and a kubernetes pointer in another namespace
		stack := setup(t, "local", `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform"}}}`)

		// When KubernetesLocationChange is called
		_, changed, err := stack.KubernetesLocationChange("hello")

		// Then it returns no change
		if err != nil || changed {
			t.Errorf("Expected no change, got %v, %v", changed, err)
		}
	})
}

func TestTerraformStack_ReconfiguredStateSnapshot(t *testing.T) {
	// setup returns a stack on the kubernetes backend whose backend pointer for remote/path holds
	// pointer. A terraform init writes a pointer at the configured location, as terraform does. The
	// returned funcs read the pointer and the args of every init.
	setup := func(t *testing.T, pointer string) (*TerraformStack, func() string, func() [][]string) {
		t.Helper()
		mocks := setupWindsorStackMocks(t, &SetupOptions{ConfigStr: `
contexts:
  mock-context:
    terraform:
      backend:
        type: kubernetes
        kubernetes:
          namespace: tfstate-moved`})
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		tfDataDir, err := mocks.Runtime.TerraformProvider.GetTFDataDir("remote/path")
		if err != nil {
			t.Fatalf("GetTFDataDir: %v", err)
		}
		pointerPath := filepath.Join(filepath.FromSlash(tfDataDir), "terraform.tfstate")
		files := map[string][]byte{pointerPath: []byte(pointer)}
		mocks.Shims.ReadFile = func(path string) ([]byte, error) {
			if data, ok := files[path]; ok {
				return data, nil
			}
			if path == pointerPath {
				return nil, os.ErrNotExist
			}
			return os.ReadFile(path)
		}
		mocks.Shims.WriteFile = func(path string, data []byte, _ os.FileMode) error {
			files[path] = data
			return nil
		}
		mocks.Shims.Remove = func(path string) error {
			delete(files, path)
			return nil
		}
		var inits [][]string
		mocks.Shell.ExecSilentWithEnvFunc = func(_ string, _ map[string]string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "init" {
				inits = append(inits, args)
				files[pointerPath] = []byte(`{"backend":{"type":"kubernetes","config":{"namespace":"tfstate-moved"}}}`)
			}
			return "", nil
		}
		mocks.Shell.ExecCaptureWithEnvFunc = func(_ string, _ map[string]string, _ ...string) (string, error) {
			return `{"lineage":"abc","serial":3,"resources":[{}]}`, nil
		}
		return stack, func() string { return string(files[pointerPath]) }, func() [][]string { return inits }
	}
	const stalePointer = `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform","secret_suffix":"old"}}}`

	t.Run("ConfiguredStateSnapshotReadsTheConfiguredLocation", func(t *testing.T) {
		// Given a pointer to an old namespace
		stack, read, inits := setup(t, stalePointer)

		// When ConfiguredStateSnapshot is called
		snapshot, err := stack.ConfiguredStateSnapshot(createTestBlueprint(), "remote/path")

		// Then it reconfigures against the configured namespace and keeps the old pointer
		if err != nil || snapshot == nil || snapshot.Lineage != "abc" {
			t.Fatalf("Expected lineage abc, got %+v, %v", snapshot, err)
		}
		got := inits()
		if len(got) != 1 || !slices.Contains(got[0], "-reconfigure") || !slices.Contains(got[0], "-backend-config=namespace=tfstate-moved") {
			t.Errorf("Expected one -reconfigure init against tfstate-moved, got %v", got)
		}
		if slices.Contains(got[0], "-migrate-state") {
			t.Errorf("Expected no -migrate-state, got %v", got[0])
		}
		if read() != stalePointer {
			t.Errorf("Expected the old pointer, got %q", read())
		}
	})

	t.Run("KubernetesStateSnapshotReadsTheGivenLocation", func(t *testing.T) {
		// Given a pointer to an old namespace and secret suffix
		stack, read, inits := setup(t, stalePointer)

		// When KubernetesStateSnapshot is called with the old location
		location := KubernetesLocation{Namespace: "system-terraform", SecretSuffix: "old"}
		snapshot, err := stack.KubernetesStateSnapshot(createTestBlueprint(), "remote/path", location)

		// Then it reconfigures against the old location and keeps the old pointer
		if err != nil || snapshot == nil || snapshot.Lineage != "abc" {
			t.Fatalf("Expected lineage abc, got %+v, %v", snapshot, err)
		}
		got := inits()
		if len(got) != 1 || !slices.Contains(got[0], "-reconfigure") {
			t.Fatalf("Expected one -reconfigure init, got %v", got)
		}
		for _, arg := range []string{"-backend-config=namespace=system-terraform", "-backend-config=secret_suffix=old"} {
			if !slices.Contains(got[0], arg) {
				t.Errorf("Expected init args to contain %q, got %v", arg, got[0])
			}
		}
		if slices.Contains(got[0], "-backend-config=namespace=tfstate-moved") {
			t.Errorf("Expected no configured namespace, got %v", got[0])
		}
		if read() != stalePointer {
			t.Errorf("Expected the old pointer, got %q", read())
		}
	})

	t.Run("ReconfigureBackendPointsThePointerAtTheConfiguredLocation", func(t *testing.T) {
		// Given a pointer to an old namespace
		stack, read, inits := setup(t, stalePointer)

		// When ReconfigureBackend is called
		if err := stack.ReconfigureBackend(createTestBlueprint(), "remote/path"); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then it runs init -reconfigure against the configured namespace and does not migrate
		got := inits()
		if len(got) != 1 || !slices.Contains(got[0], "-reconfigure") || !slices.Contains(got[0], "-backend-config=namespace=tfstate-moved") {
			t.Fatalf("Expected one -reconfigure init against tfstate-moved, got %v", got)
		}
		if slices.Contains(got[0], "-migrate-state") {
			t.Errorf("Expected no -migrate-state, got %v", got[0])
		}
		if !strings.Contains(read(), "tfstate-moved") {
			t.Errorf("Expected the pointer at tfstate-moved, got %q", read())
		}
	})
}

// =============================================================================
// Test Private Methods
// =============================================================================

func TestTerraformStack_initComponent_KubernetesNamespace(t *testing.T) {
	// setup returns a stack on the kubernetes backend whose backend pointer holds pointerJSON,
	// and a func that returns the args of every terraform init it ran.
	setup := func(t *testing.T, pointerJSON string) (*TerraformStack, func() [][]string) {
		t.Helper()
		mocks := setupWindsorStackMocks(t, &SetupOptions{ConfigStr: `
contexts:
  mock-context:
    terraform:
      backend:
        type: kubernetes`})
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		mocks.Shims.ReadFile = func(path string) ([]byte, error) {
			if pointerJSON == "" {
				return nil, os.ErrNotExist
			}
			return []byte(pointerJSON), nil
		}
		var inits [][]string
		mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if len(args) > 1 && args[1] == "init" {
				inits = append(inits, args)
			}
			return "", nil
		}
		return stack, func() [][]string { return inits }
	}
	component := &blueprintv1alpha1.TerraformComponent{Path: "dns", FullPath: "/project/terraform/dns"}
	vars := map[string]string{"TF_DATA_DIR": "/tmp/scratch/.terraform/dns"}
	args := &envvars.TerraformArgs{
		InitArgs:            []string{"-backend=true", "-backend-config=secret_suffix=dns", "-backend-config=namespace=system-terraform"},
		KubernetesNamespace: "system-terraform",
	}
	const legacyPointer = `{"backend":{"type":"kubernetes","config":{"namespace":null,"secret_suffix":"dns"}}}`

	t.Run("MigratesStateWhenThePointerNamesAnotherNamespace", func(t *testing.T) {
		// Given a pointer that keeps the state in default
		stack, inits := setup(t, legacyPointer)

		// When an apply path inits the component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then terraform copies the state into the configured namespace
		got := inits()
		if len(got) != 1 {
			t.Fatalf("Expected one init, got %v", got)
		}
		for _, flag := range []string{"-migrate-state", "-force-copy", "-backend-config=namespace=system-terraform"} {
			if !slices.Contains(got[0], flag) {
				t.Errorf("Expected init args to contain %q, got %v", flag, got[0])
			}
		}
	})

	t.Run("ReportsTheMoveUnderTheCallersOperation", func(t *testing.T) {
		// Given a pointer that keeps the state in default and an operation in progress
		stack, _ := setup(t, legacyPointer)
		rec := &eventRecorder{}
		ctx, done := presenter.Begin(presenter.NewContext(context.Background(), rec), "terraform:dns", "Applying dns")
		defer done(nil)

		// When an apply path inits the component
		if err := stack.runTerraformInit(ctx, component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the move message nests under that operation
		var opID, parentID string
		for _, e := range rec.events {
			if e.Kind == presenter.KindApplying {
				opID = e.ID
			}
			if e.Kind == presenter.KindMessage && strings.Contains(e.Message, "Moved terraform state of dns from namespace default to system-terraform") {
				parentID = e.ParentID
			}
		}
		if parentID == "" || parentID != opID {
			t.Errorf("Expected the move message under operation %q, got parent %q in %+v", opID, parentID, rec.events)
		}
	})

	t.Run("PlanReadsThePointerNamespaceWithoutMigrating", func(t *testing.T) {
		// Given a pointer that keeps the state in default
		stack, inits := setup(t, legacyPointer)

		// When a plan inits the component
		if err := stack.runTerraformInitReadOnly(component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then terraform reconfigures against default and does not migrate
		got := strings.Join(inits()[0], " ")
		if !strings.Contains(got, "-reconfigure") || !strings.Contains(got, "-backend-config=namespace=default") {
			t.Errorf("Expected -reconfigure against namespace default, got %s", got)
		}
		if strings.Contains(got, "-migrate-state") || strings.Contains(got, "namespace=system-terraform") {
			t.Errorf("Expected no migration and no configured namespace, got %s", got)
		}
	})

	t.Run("ApplyAfterPlanStillMigrates", func(t *testing.T) {
		// Given a plan already ran init against the old namespace in this process
		stack, inits := setup(t, legacyPointer)
		if err := stack.runTerraformInitReadOnly(component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// When an apply path inits the same component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the init cache does not skip the migration
		got := inits()
		if len(got) != 2 || !slices.Contains(got[1], "-migrate-state") {
			t.Errorf("Expected a second init with -migrate-state, got %v", got)
		}
	})

	t.Run("RunsAPlainInitWhenTheNamespaceMatches", func(t *testing.T) {
		// Given a pointer in the configured namespace
		stack, inits := setup(t, `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform"}}}`)

		// When an apply path inits the component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then no migration or reconfigure flag is added
		got := strings.Join(inits()[0], " ")
		if strings.Contains(got, "-migrate-state") || strings.Contains(got, "-reconfigure") {
			t.Errorf("Expected a plain init, got %s", got)
		}
	})

	t.Run("RunsAPlainInitWithoutAPointer", func(t *testing.T) {
		// Given no backend pointer
		stack, inits := setup(t, "")

		// When an apply path inits the component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then no migration flag is added
		if got := strings.Join(inits()[0], " "); strings.Contains(got, "-migrate-state") {
			t.Errorf("Expected a plain init, got %s", got)
		}
	})

	t.Run("RunsAPlainInitWhenTheConfigSetsNoNamespace", func(t *testing.T) {
		// Given a pointer namespace that backend.tfvars set, and no namespace in the config
		stack, inits := setup(t, `{"backend":{"type":"kubernetes","config":{"namespace":"tfstate"}}}`)
		unset := &envvars.TerraformArgs{InitArgs: []string{"-backend=true", "-backend-config=secret_suffix=dns"}}

		// When an apply path and a plan init the component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, unset, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if err := stack.runTerraformInitReadOnly(component, vars, nil, unset, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then neither adds a migration or reconfigure flag
		for _, args := range inits() {
			if got := strings.Join(args, " "); strings.Contains(got, "-migrate-state") || strings.Contains(got, "-reconfigure") {
				t.Errorf("Expected a plain init, got %s", got)
			}
		}
	})

	t.Run("IgnoresAPointerForAnotherBackendType", func(t *testing.T) {
		// Given a local pointer, as after the bootstrap pivot
		stack, inits := setup(t, `{"backend":{"type":"local","config":{"path":"/tmp/state"}}}`)

		// When a state migration inits the component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, "-migrate-state", "-force-copy"); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the caller's flags are passed once and unchanged
		got := inits()[0]
		count := 0
		for _, arg := range got {
			if arg == "-migrate-state" {
				count++
			}
		}
		if count != 1 || slices.Contains(got, "-reconfigure") {
			t.Errorf("Expected the caller's flags only, got %v", got)
		}
	})
}

func TestTerraformStack_initComponent_BackendConfigDrift(t *testing.T) {
	// setup returns a stack on the kubernetes backend whose backend pointer holds pointerJSON,
	// and a func that returns the args of every terraform init it ran.
	setupBackend := func(t *testing.T, backendType, pointerJSON string) (*TerraformStack, func() [][]string) {
		t.Helper()
		mocks := setupWindsorStackMocks(t, &SetupOptions{ConfigStr: `
contexts:
  mock-context:
    terraform:
      backend:
        type: ` + backendType})
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		mocks.Shims.ReadFile = func(path string) ([]byte, error) {
			return []byte(pointerJSON), nil
		}
		var inits [][]string
		mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if len(args) > 1 && args[1] == "init" {
				inits = append(inits, args)
			}
			return "", nil
		}
		return stack, func() [][]string { return inits }
	}
	setup := func(t *testing.T, pointerJSON string) (*TerraformStack, func() [][]string) {
		t.Helper()
		return setupBackend(t, "kubernetes", pointerJSON)
	}
	component := &blueprintv1alpha1.TerraformComponent{Path: "cni", FullPath: "/project/terraform/cni"}
	vars := map[string]string{"TF_DATA_DIR": "/tmp/scratch/.terraform/cni"}
	args := &envvars.TerraformArgs{
		InitArgs: []string{
			"-backend=true",
			"-backend-config=secret_suffix=cni",
			"-backend-config=namespace=system-terraform",
			"-backend-config=config_path=../../contexts/home/.kube/admin",
		},
		KubernetesNamespace: "system-terraform",
	}
	pointer := func(configPath string) string {
		return `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform","secret_suffix":"cni","config_path":` + configPath + `,"config_context":null}}}`
	}

	t.Run("ReconfiguresWhenOnlyTheConfigPathDiffers", func(t *testing.T) {
		// Given a pointer whose config_path differs and whose location matches
		stack, inits := setup(t, pointer(`"../../contexts/home/.kube/config"`))

		// When an apply path inits a component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then terraform reconfigures and copies no state
		got := inits()[0]
		if !slices.Contains(got, "-reconfigure") {
			t.Errorf("Expected -reconfigure, got %v", got)
		}
		if slices.Contains(got, "-migrate-state") {
			t.Errorf("Expected no -migrate-state, got %v", got)
		}
	})

	t.Run("ReconfiguresAReadOnlyInitWithoutMovingState", func(t *testing.T) {
		// Given the same pointer
		stack, inits := setup(t, pointer(`"../../contexts/home/.kube/config"`))

		// When a plan path inits the component
		if err := stack.runTerraformInitReadOnly(component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then terraform reconfigures and copies no state
		got := inits()[0]
		if !slices.Contains(got, "-reconfigure") || slices.Contains(got, "-migrate-state") {
			t.Errorf("Expected -reconfigure only, got %v", got)
		}
	})

	t.Run("ReconfiguresWhenTheArgsSetAFieldThePointerLeavesNull", func(t *testing.T) {
		// Given args that set config_context and a pointer where it is null
		stack, inits := setup(t, pointer(`"../../contexts/home/.kube/admin"`))
		withContext := &envvars.TerraformArgs{
			InitArgs:            append(slices.Clone(args.InitArgs), "-backend-config=config_context=admin@home"),
			KubernetesNamespace: args.KubernetesNamespace,
		}

		// When an apply path inits the component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, withContext, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then terraform reconfigures
		if !slices.Contains(inits()[0], "-reconfigure") {
			t.Errorf("Expected -reconfigure, got %v", inits()[0])
		}
	})

	t.Run("RunsAPlainInitWhenTheConfigPathIsTheSameAbsolutePath", func(t *testing.T) {
		// Given a pointer that holds the absolute form of the generated relative path
		stack, inits := setup(t, pointer(`"/project/contexts/home/.kube/admin"`))

		// When an apply path inits the component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then no flag is added
		if got := strings.Join(inits()[0], " "); strings.Contains(got, "-reconfigure") || strings.Contains(got, "-migrate-state") {
			t.Errorf("Expected a plain init, got %s", got)
		}
	})

	t.Run("RunsAPlainInitWhenThePointerMatches", func(t *testing.T) {
		// Given a pointer that matches the args and sets a field the args do not
		stack, inits := setup(t, `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform","secret_suffix":"cni","config_path":"../../contexts/home/.kube/admin","insecure":false}}}`)

		// When an apply path inits the component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then no flag is added
		if got := strings.Join(inits()[0], " "); strings.Contains(got, "-reconfigure") || strings.Contains(got, "-migrate-state") {
			t.Errorf("Expected a plain init, got %s", got)
		}
	})

	t.Run("KeepsTheMigrationWhenTheNamespaceAlsoDiffers", func(t *testing.T) {
		// Given a pointer with another namespace and another config_path
		stack, inits := setup(t, `{"backend":{"type":"kubernetes","config":{"namespace":null,"secret_suffix":"cni","config_path":"../../contexts/home/.kube/config"}}}`)

		// When an apply path inits the component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the state moves and no reconfigure flag is added
		got := inits()[0]
		if !slices.Contains(got, "-migrate-state") || slices.Contains(got, "-reconfigure") {
			t.Errorf("Expected -migrate-state only, got %v", got)
		}
	})

	t.Run("RunsAPlainInitForAnotherBackendType", func(t *testing.T) {
		// Given a kubernetes backend and an s3 pointer whose region differs
		stack, inits := setup(t, `{"backend":{"type":"s3","config":{"region":"us-east-1"}}}`)
		s3Args := &envvars.TerraformArgs{InitArgs: []string{"-backend-config=region=us-west-2"}}

		// When an apply path inits the component
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, s3Args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the check leaves the pointer to terraform
		if slices.Contains(inits()[0], "-reconfigure") {
			t.Errorf("Expected no -reconfigure, got %v", inits()[0])
		}
	})

	for _, tc := range []struct {
		name        string
		backendType string
		pointer     string
		initArgs    []string
		reconfigure bool
	}{
		{"S3ReconfiguresWhenTheProfileDiffers", "s3", `{"backend":{"type":"s3","config":{"bucket":"b","key":"k","profile":"old"}}}`, []string{"-backend-config=key=k", "-backend-config=bucket=b", "-backend-config=profile=new"}, true},
		{"S3ReconfiguresWhenAPathDiffers", "s3", `{"backend":{"type":"s3","config":{"bucket":"b","shared_config_files":["x"],"custom_ca_bundle":"/c/old.pem"}}}`, []string{"-backend-config=bucket=b", "-backend-config=custom_ca_bundle=../../c/new.pem"}, true},
		{"S3KeepsTheStateWhenTheBucketDiffers", "s3", `{"backend":{"type":"s3","config":{"bucket":"old","key":"k"}}}`, []string{"-backend-config=bucket=new", "-backend-config=key=k"}, false},
		{"S3KeepsTheStateWhenTheRegionDiffers", "s3", `{"backend":{"type":"s3","config":{"bucket":"b","region":"us-east-1"}}}`, []string{"-backend-config=bucket=b", "-backend-config=region=us-west-2"}, false},
		{"AzurermReconfiguresWhenTheTokenFileDiffers", "azurerm", `{"backend":{"type":"azurerm","config":{"container_name":"c","oidc_token_file_path":"old"}}}`, []string{"-backend-config=container_name=c", "-backend-config=oidc_token_file_path=new"}, true},
		{"AzurermKeepsTheStateWhenTheContainerDiffers", "azurerm", `{"backend":{"type":"azurerm","config":{"container_name":"old"}}}`, []string{"-backend-config=container_name=new"}, false},
		{"GcsReconfiguresWhenTheCredentialsDiffer", "gcs", `{"backend":{"type":"gcs","config":{"bucket":"b","credentials":"old"}}}`, []string{"-backend-config=bucket=b", "-backend-config=credentials=new"}, true},
		{"GcsKeepsTheStateWhenThePrefixDiffers", "gcs", `{"backend":{"type":"gcs","config":{"bucket":"b","prefix":"old"}}}`, []string{"-backend-config=bucket=b", "-backend-config=prefix=new"}, false},
		{"LocalKeepsTheStateWhenThePathDiffers", "local", `{"backend":{"type":"local","config":{"path":"/old"}}}`, []string{"-backend-config=path=/new"}, false},
		{"KubernetesKeepsTheStateWhenTheSuffixAndTheConfigPathDiffer", "kubernetes", `{"backend":{"type":"kubernetes","config":{"namespace":"n","secret_suffix":"old","config_path":"old"}}}`, []string{"-backend-config=namespace=n", "-backend-config=secret_suffix=new", "-backend-config=config_path=new"}, false},
		{"KubernetesReconfiguresWhenThePointerLeavesTheDefaultNamespaceNull", "kubernetes", `{"backend":{"type":"kubernetes","config":{"namespace":null,"secret_suffix":"s","config_path":"old"}}}`, []string{"-backend-config=namespace=default", "-backend-config=secret_suffix=s", "-backend-config=config_path=new"}, true},
		{"S3KeepsTheStateWhenTheProfileAnd_bucket_Differ", "s3", `{"backend":{"type":"s3","config":{"bucket":"old","profile":"old"}}}`, []string{"-backend-config=bucket=new", "-backend-config=profile=new"}, false},
		{"S3KeepsTheStateWhenTheProfileAnd_key_Differ", "s3", `{"backend":{"type":"s3","config":{"key":"old","profile":"old"}}}`, []string{"-backend-config=key=new", "-backend-config=profile=new"}, false},
		{"S3KeepsTheStateWhenTheProfileAnd_region_Differ", "s3", `{"backend":{"type":"s3","config":{"region":"old","profile":"old"}}}`, []string{"-backend-config=region=new", "-backend-config=profile=new"}, false},
		{"S3KeepsTheStateWhenTheProfileAnd_endpoint_Differ", "s3", `{"backend":{"type":"s3","config":{"endpoint":"old","profile":"old"}}}`, []string{"-backend-config=endpoint=new", "-backend-config=profile=new"}, false},
		{"S3KeepsTheStateWhenTheProfileAnd_workspace_key_prefix_Differ", "s3", `{"backend":{"type":"s3","config":{"workspace_key_prefix":"old","profile":"old"}}}`, []string{"-backend-config=workspace_key_prefix=new", "-backend-config=profile=new"}, false},
		{"S3KeepsTheStateWhenTheKeyDiffersOnlyInSlashes", "s3", `{"backend":{"type":"s3","config":{"key":"a//k","profile":"old"}}}`, []string{"-backend-config=key=a/k", "-backend-config=profile=new"}, false},
		{"S3KeepsTheStateWhenTheLastOfTwoKeysDiffers", "s3", `{"backend":{"type":"s3","config":{"key":"old","profile":"old"}}}`, []string{"-backend-config=key=old", "-backend-config=key=new", "-backend-config=profile=new"}, false},
		{"S3KeepsTheStateWhenTheEndpointIsRemoved", "s3", `{"backend":{"type":"s3","config":{"bucket":"b","endpoint":"https://old","profile":"old"}}}`, []string{"-backend-config=bucket=b", "-backend-config=profile=new"}, false},
		{"AzurermKeepsTheStateWhenTheTokenFileAnd_storage_account_name_Differ", "azurerm", `{"backend":{"type":"azurerm","config":{"storage_account_name":"old","oidc_token_file_path":"old"}}}`, []string{"-backend-config=storage_account_name=new", "-backend-config=oidc_token_file_path=new"}, false},
		{"AzurermKeepsTheStateWhenTheTokenFileAnd_container_name_Differ", "azurerm", `{"backend":{"type":"azurerm","config":{"container_name":"old","oidc_token_file_path":"old"}}}`, []string{"-backend-config=container_name=new", "-backend-config=oidc_token_file_path=new"}, false},
		{"AzurermKeepsTheStateWhenTheTokenFileAnd_key_Differ", "azurerm", `{"backend":{"type":"azurerm","config":{"key":"old","oidc_token_file_path":"old"}}}`, []string{"-backend-config=key=new", "-backend-config=oidc_token_file_path=new"}, false},
		{"AzurermKeepsTheStateWhenTheTokenFileAnd_resource_group_name_Differ", "azurerm", `{"backend":{"type":"azurerm","config":{"resource_group_name":"old","oidc_token_file_path":"old"}}}`, []string{"-backend-config=resource_group_name=new", "-backend-config=oidc_token_file_path=new"}, false},
		{"AzurermKeepsTheStateWhenTheTokenFileAnd_subscription_id_Differ", "azurerm", `{"backend":{"type":"azurerm","config":{"subscription_id":"old","oidc_token_file_path":"old"}}}`, []string{"-backend-config=subscription_id=new", "-backend-config=oidc_token_file_path=new"}, false},
		{"AzurermKeepsTheStateWhenTheTokenFileAnd_environment_Differ", "azurerm", `{"backend":{"type":"azurerm","config":{"environment":"old","oidc_token_file_path":"old"}}}`, []string{"-backend-config=environment=new", "-backend-config=oidc_token_file_path=new"}, false},
		{"AzurermKeepsTheStateWhenTheTokenFileAnd_endpoint_Differ", "azurerm", `{"backend":{"type":"azurerm","config":{"endpoint":"old","oidc_token_file_path":"old"}}}`, []string{"-backend-config=endpoint=new", "-backend-config=oidc_token_file_path=new"}, false},
		{"GcsKeepsTheStateWhenTheCredentialsAnd_bucket_Differ", "gcs", `{"backend":{"type":"gcs","config":{"bucket":"old","credentials":"old"}}}`, []string{"-backend-config=bucket=new", "-backend-config=credentials=new"}, false},
		{"GcsKeepsTheStateWhenTheCredentialsAnd_prefix_Differ", "gcs", `{"backend":{"type":"gcs","config":{"prefix":"old","credentials":"old"}}}`, []string{"-backend-config=prefix=new", "-backend-config=credentials=new"}, false},
		{"GcsKeepsTheStateWhenTheCredentialsAnd_storage_custom_endpoint_Differ", "gcs", `{"backend":{"type":"gcs","config":{"storage_custom_endpoint":"old","credentials":"old"}}}`, []string{"-backend-config=storage_custom_endpoint=new", "-backend-config=credentials=new"}, false},
		{"LocalKeepsTheStateWhenAnotherSettingAnd_path_Differ", "local", `{"backend":{"type":"local","config":{"path":"/old","other":"old"}}}`, []string{"-backend-config=path=/new", "-backend-config=other=new"}, false},
		{"LocalKeepsTheStateWhenAnotherSettingAnd_workspace_dir_Differ", "local", `{"backend":{"type":"local","config":{"workspace_dir":"/old","other":"old"}}}`, []string{"-backend-config=workspace_dir=/new", "-backend-config=other=new"}, false},
		{"LocalReconfiguresWhenOnlyAnotherSettingDiffers", "local", `{"backend":{"type":"local","config":{"path":"/project/state","other":"old"}}}`, []string{"-backend-config=path=../../state", "-backend-config=other=new"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a pointer for the configured backend type that differs from the args
			stack, inits := setupBackend(t, tc.backendType, tc.pointer)

			// When an apply path inits the component
			if err := stack.runTerraformInit(context.Background(), component, vars, nil, &envvars.TerraformArgs{InitArgs: tc.initArgs}, defaultInitFlags...); err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}

			// Then -reconfigure appears only for a field outside the state location
			if got := slices.Contains(inits()[0], "-reconfigure"); got != tc.reconfigure {
				t.Errorf("Expected -reconfigure %v, got %v in %v", tc.reconfigure, got, inits()[0])
			}
		})
	}

	for _, tc := range []struct {
		name        string
		pointer     string
		tfvars      string
		reconfigure bool
	}{
		{"BucketInTheTfvarsFileDiffers", `{"bucket":"old","profile":"old"}`, `bucket = "new"`, false},
		{"EndpointInTheTfvarsFileDiffers", `{"bucket":"b","endpoints":{"s3":"https://old","iam":null},"profile":"old"}`, "bucket = \"b\"\nendpoints = { s3 = \"https://new\" }", false},
		{"TfvarsFileDoesNotParse", `{"bucket":"b","profile":"old"}`, `bucket = `, false},
		{"LocationInTheTfvarsFileMatches", `{"bucket":"b","endpoints":{"s3":"https://e","iam":null},"profile":"old"}`, "bucket = \"b\"\nendpoints = { s3 = \"https://e\" }", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a changed profile and a backend.tfvars file that sets the location
			stack, inits := setupBackend(t, "s3", "")
			stack.shims.ReadFile = func(path string) ([]byte, error) {
				switch {
				case strings.HasSuffix(path, "backend.tfvars"):
					return []byte(tc.tfvars), nil
				case strings.HasSuffix(path, "terraform.tfstate") && !strings.Contains(path, "windsor-held"):
					return []byte(`{"backend":{"type":"s3","config":` + tc.pointer + `}}`), nil
				}
				return nil, os.ErrNotExist
			}
			fileArgs := &envvars.TerraformArgs{InitArgs: []string{"-backend-config=/c/backend.tfvars", "-backend-config=profile=new"}}

			// When an apply path inits the component
			if err := stack.runTerraformInit(context.Background(), component, vars, nil, fileArgs, defaultInitFlags...); err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}

			// Then -reconfigure appears only when the location matches
			if got := slices.Contains(inits()[0], "-reconfigure"); got != tc.reconfigure {
				t.Errorf("Expected -reconfigure %v, got %v in %v", tc.reconfigure, got, inits()[0])
			}
		})
	}

	t.Run("PlanDoesNotReconfigureWhenTheNamespaceAndTheSuffixDiffer", func(t *testing.T) {
		// Given a pointer with another namespace and another secret suffix
		stack, inits := setup(t, `{"backend":{"type":"kubernetes","config":{"namespace":"old","secret_suffix":"old","config_path":"../../contexts/home/.kube/admin"}}}`)

		// When a plan path inits the component
		if err := stack.runTerraformInitReadOnly(component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the pointer stays on the old location
		if slices.Contains(inits()[0], "-reconfigure") {
			t.Errorf("Expected no -reconfigure, got %v", inits()[0])
		}
	})

	for _, tc := range []struct {
		name     string
		pointer  string
		readOnly bool
		want     string
		avoid    string
	}{
		{"HintsAtAManualMoveWhenTheSuffixDiffers", `{"namespace":"system-terraform","secret_suffix":"old"}`, false, "init -migrate-state -force-copy' in /project/terraform/cni", "Run windsor apply"},
		{"HintsAtApplyWhenAPlanFindsAnotherNamespace", `{"namespace":"old","secret_suffix":"old"}`, true, "Run windsor apply", "-migrate-state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a changed state location and a terraform that refuses the init
			stack, _ := setup(t, `{"backend":{"type":"kubernetes","config":`+tc.pointer+`}}`)
			refused := errors.New("Backend configuration changed")
			stack.runtime.Shell.(*shell.MockShell).ExecSilentWithEnvFunc = func(string, map[string]string, ...string) (string, error) {
				return "", refused
			}

			// When the component inits
			err := stack.initComponent(context.Background(), component, vars, nil, args, tc.readOnly, defaultInitFlags...)

			// Then the error keeps the terraform text and has a hint that says how to move the state
			if !errors.Is(err, refused) || !strings.Contains(err.Error(), refused.Error()) {
				t.Errorf("Expected the terraform error, got %v", err)
			}
			hinted := werror.Find(err)
			if hinted == nil {
				t.Fatalf("Expected a hint, got %v", err)
			}
			if !strings.Contains(hinted.Remediation, tc.want) || strings.Contains(hinted.Remediation, tc.avoid) {
				t.Errorf("Expected a hint with %q and without %q, got %q", tc.want, tc.avoid, hinted.Remediation)
			}
		})
	}

	t.Run("DoesNotReuseAPlainInitForADriftedPointer", func(t *testing.T) {
		// Given a plain init that the cache holds
		stack, inits := setup(t, pointer(`"../../contexts/home/.kube/admin"`))
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// When the pointer drifts and the component inits again
		stack.shims.ReadFile = func(path string) ([]byte, error) {
			return []byte(pointer(`"../../contexts/home/.kube/config"`)), nil
		}
		if err := stack.runTerraformInit(context.Background(), component, vars, nil, args, defaultInitFlags...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the second init reconfigures
		got := inits()
		if len(got) != 2 || !slices.Contains(got[1], "-reconfigure") {
			t.Errorf("Expected a second init with -reconfigure, got %v", got)
		}
	})
}

func TestTerraformStack_kubernetesLocationChange(t *testing.T) {
	// setup returns a stack whose configured backend type is backendType and whose backend pointer
	// holds pointerJSON.
	setup := func(t *testing.T, backendType, pointerJSON string) *TerraformStack {
		t.Helper()
		mocks := setupWindsorStackMocks(t, &SetupOptions{ConfigStr: `
contexts:
  mock-context:
    terraform:
      backend:
        type: ` + backendType})
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		mocks.Shims.ReadFile = func(string) ([]byte, error) {
			if pointerJSON == "" {
				return nil, os.ErrNotExist
			}
			return []byte(pointerJSON), nil
		}
		return stack
	}
	vars := map[string]string{"TF_DATA_DIR": "/tmp/scratch/.terraform/dns"}
	argsFor := func(namespace string, initArgs ...string) *envvars.TerraformArgs {
		return &envvars.TerraformArgs{InitArgs: initArgs, KubernetesNamespace: namespace}
	}

	cases := []struct {
		name        string
		backendType string
		pointer     string
		args        *envvars.TerraformArgs
		wantChanged bool
		wantFrom    KubernetesLocation
	}{
		{
			name:        "NamespaceDiffers",
			backendType: "kubernetes",
			pointer:     `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform","secret_suffix":"dns"}}}`,
			args:        argsFor("tfstate", "-backend-config=secret_suffix=dns"),
			wantChanged: true,
			wantFrom:    KubernetesLocation{Namespace: "system-terraform", SecretSuffix: "dns"},
		},
		{
			name:        "SuffixDiffers",
			backendType: "kubernetes",
			pointer:     `{"backend":{"type":"kubernetes","config":{"namespace":"tfstate","secret_suffix":"old"}}}`,
			args:        argsFor("tfstate", "-backend-config=secret_suffix=dns"),
			wantChanged: true,
			wantFrom:    KubernetesLocation{Namespace: "tfstate", SecretSuffix: "old"},
		},
		{
			name:        "MissingPointerNamespaceMeansDefault",
			backendType: "kubernetes",
			pointer:     `{"backend":{"type":"kubernetes","config":{"namespace":null,"secret_suffix":"dns"}}}`,
			args:        argsFor("", "-backend-config=namespace=tfstate", "-backend-config=secret_suffix=dns"),
			wantChanged: true,
			wantFrom:    KubernetesLocation{Namespace: "default", SecretSuffix: "dns"},
		},
		{
			name:        "LocationsMatch",
			backendType: "kubernetes",
			pointer:     `{"backend":{"type":"kubernetes","config":{"namespace":"tfstate","secret_suffix":"dns"}}}`,
			args:        argsFor("tfstate", "-backend-config=secret_suffix=dns"),
		},
		{
			name:        "NoNamespaceConfigured",
			backendType: "kubernetes",
			pointer:     `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform","secret_suffix":"dns"}}}`,
			args:        argsFor("", "-backend-config=secret_suffix=dns"),
		},
		{
			name:        "NoSuffixConfigured",
			backendType: "kubernetes",
			pointer:     `{"backend":{"type":"kubernetes","config":{"namespace":"tfstate","secret_suffix":"old"}}}`,
			args:        argsFor("tfstate"),
		},
		{
			name:        "LocalPointer",
			backendType: "kubernetes",
			pointer:     `{"backend":{"type":"local","config":{"path":"/state/dns.tfstate"}}}`,
			args:        argsFor("tfstate"),
		},
		{
			name:        "NoPointer",
			backendType: "kubernetes",
			args:        argsFor("tfstate"),
		},
		{
			name:        "PointerDoesNotParse",
			backendType: "kubernetes",
			pointer:     "{",
			args:        argsFor("tfstate"),
		},
		{
			name:        "ConfiguredBackendIsLocal",
			backendType: "local",
			pointer:     `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform"}}}`,
			args:        argsFor("tfstate"),
		},
		{
			name:        "NoTerraformArgs",
			backendType: "kubernetes",
			pointer:     `{"backend":{"type":"kubernetes","config":{"namespace":"system-terraform"}}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given a configured backend, a backend pointer, and the init args
			stack := setup(t, tc.backendType, tc.pointer)

			// When kubernetesLocationChange is called
			from, changed := stack.kubernetesLocationChange(vars, tc.args)

			// Then it reports a change only when the locations differ
			if changed != tc.wantChanged || from != tc.wantFrom {
				t.Errorf("Expected %+v, %v, got %+v, %v", tc.wantFrom, tc.wantChanged, from, changed)
			}
		})
	}
}

// =============================================================================
// Test Helpers
// =============================================================================

func TestBackendArgValue(t *testing.T) {
	initArgs := []string{"-backend=true", "-backend-config=secret_suffix=dns", "-backend-config=namespace="}

	t.Run("ReturnsTheValueOfASetField", func(t *testing.T) {
		// When backendArgValue reads a field that initArgs sets
		value, ok := backendArgValue(initArgs, "secret_suffix")

		// Then it returns the value
		if !ok || value != "dns" {
			t.Errorf("Expected dns, got %q, %v", value, ok)
		}
	})

	t.Run("ReturnsAnEmptyValueThatIsSet", func(t *testing.T) {
		// When backendArgValue reads a field that initArgs sets to an empty value
		value, ok := backendArgValue(initArgs, "namespace")

		// Then it returns the empty value and true
		if !ok || value != "" {
			t.Errorf("Expected an empty value and true, got %q, %v", value, ok)
		}
	})

	t.Run("ReturnsFalseForAMissingField", func(t *testing.T) {
		// When backendArgValue reads a field that initArgs does not set
		_, ok := backendArgValue(initArgs, "config_path")

		// Then it returns false
		if ok {
			t.Error("Expected false for a missing field")
		}
	})
}
