// The Project is the top level object of a Windsor command.
// It creates the runtime, the composer, the provisioner, and the workstation for a context.
// It runs the configure, initialize, up, bootstrap, and cleanup sequences with these objects.

package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/shims"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/provisioner"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/tools"
	"github.com/windsorcli/cli/pkg/workstation"
)

// =============================================================================
// Types
// =============================================================================

// Project holds the runtime, composer, provisioner and workstation of one context.
type Project struct {
	Runtime          *runtime.Runtime
	configHandler    config.ConfigHandler
	contextName      string
	projectRoot      string
	Provisioner      *provisioner.Provisioner
	Composer         *composer.Composer
	Workstation      *workstation.Workstation
	toolRequirements *tools.Requirements
	keepSourcePins   bool
	shims            *shims.Shims
}

// =============================================================================
// Constructor
// =============================================================================

// NewProject creates a Project for contextName and creates the runtime, composer and provisioner.
// It uses the current context, or "local", when contextName is empty. A non-empty contextName also sets the context of the config handler.
// It creates the Workstation only for a dev context. EnsureWorkstation creates it for other contexts after Configure.
// The fields of an optional Project in opts replace the default objects. Tests use this to inject mocks.
// It panics when the runtime has no config handler.
func NewProject(contextName string, opts ...*Project) *Project {
	var overrides *Project
	if len(opts) > 0 && opts[0] != nil {
		overrides = opts[0]
	}

	var rt *runtime.Runtime
	if overrides != nil && overrides.Runtime != nil {
		rt = overrides.Runtime
	} else {
		rt = runtime.NewRuntime()
	}

	if rt.ConfigHandler == nil {
		panic("config handler is required on runtime")
	}

	if contextName == "" {
		contextName = rt.ConfigHandler.GetContext()
		if contextName == "" {
			contextName = "local"
		}
	} else {
		rt.ConfigHandler = rt.ConfigHandler.WithContext(contextName)
	}

	rt.ContextName = contextName
	rt.ConfigRoot = filepath.Join(rt.Base(), "contexts", contextName)

	var comp *composer.Composer
	if overrides != nil && overrides.Composer != nil {
		comp = overrides.Composer
	} else {
		comp = composer.NewComposer(rt)
	}

	var ws *workstation.Workstation
	if overrides != nil && overrides.Workstation != nil {
		ws = overrides.Workstation
	} else if rt.ConfigHandler.IsDevMode(contextName) {
		ws = workstation.NewWorkstation(rt)
	}

	var prov *provisioner.Provisioner
	if overrides != nil && overrides.Provisioner != nil {
		prov = overrides.Provisioner
	} else {
		prov = provisioner.NewProvisioner(rt, comp.BlueprintHandler)
	}

	return &Project{
		Runtime:       rt,
		configHandler: rt.ConfigHandler,
		contextName:   rt.ContextName,
		projectRoot:   rt.ProjectRoot,
		Provisioner:   prov,
		Composer:      comp,
		Workstation:   ws,
		shims:         shims.NewShims(),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// SetToolRequirements sets the tool families that Initialize checks.
// When it is not called, Initialize checks all tool families.
// A command that does not use a tool calls it, so the operator does not have to install that tool.
func (p *Project) SetToolRequirements(reqs tools.Requirements) {
	p.toolRequirements = &reqs
}

// KeepSourcePins makes Initialize pin each source to the digest that the cluster runs, from the first blueprint load.
func (p *Project) KeepSourcePins() {
	p.keepSourcePins = true
}

// Configure resolves the configuration of the project with flagOverrides and loads the environment variables.
// It returns an error when resolution or the environment load fails.
func (p *Project) Configure(flagOverrides map[string]any) error {
	if err := p.Runtime.ResolveConfig(flagOverrides); err != nil {
		return err
	}
	if err := p.Runtime.LoadEnvironment(false); err != nil {
		return werror.Wrap(err, "failed to load environment")
	}
	return nil
}

// EnsureWorkstation creates the Workstation when it is nil and workstation.runtime is set.
// Call it before code that uses p.Workstation.
func (p *Project) EnsureWorkstation() {
	if p.Workstation == nil && p.configHandler.GetString("workstation.runtime") != "" {
		p.Workstation = workstation.NewWorkstation(p.Runtime)
	}
}

// ComposeBlueprint generates the context ID and loads the blueprint from blueprintURL or the default sources.
// It does not write files or generate infrastructure. Use it when only the composed blueprint is necessary.
func (p *Project) ComposeBlueprint(blueprintURL ...string) error {
	if err := p.configHandler.GenerateContextID(); err != nil {
		return werror.Wrap(err, "failed to generate context ID")
	}
	if err := p.Composer.BlueprintHandler.LoadBlueprint(blueprintURL...); err != nil {
		return err
	}
	return nil
}

// ListArtifacts composes the blueprint and returns its artifact inventory. It adds the facet trace to opts, except
// for whole sources, because the trace must collect during composition. Its errors hide sensitive values.
func (p *Project) ListArtifacts(opts inventory.Options) (*inventory.Result, error) {
	handler := p.Composer.BlueprintHandler
	if base, ok := handler.(*blueprint.BaseBlueprintHandler); ok && !opts.All {
		collector := blueprint.NewTraceCollector()
		base.SetTraceCollector(collector)
		opts.Trace = collector
	}
	if err := p.ComposeBlueprint(); err != nil {
		return nil, p.Redactor().RedactError(err)
	}
	composed := handler.Generate()
	if composed == nil {
		return nil, fmt.Errorf("failed to generate blueprint")
	}
	display, _ := blueprint.RenderForDisplay(composed, false, handler.GetDeferredPaths()).(*blueprintv1alpha1.Blueprint)
	return inventory.NewLister(p.Runtime, p.Composer.ArtifactBuilder).List(display, opts)
}

// Redactor returns a redactor for the sensitive values of the context and of the composed config scope.
// Call it after composition, because a facet can set a sensitive value.
func (p *Project) Redactor() *config.SensitiveRedactor {
	return config.NewContextRedactor(
		p.Runtime.ConfigHandler, p.Runtime.Evaluator, p.Composer.BlueprintHandler.GetConfigScope())
}

// Initialize prepares the workstation, loads the blueprint, saves the config and generates the infrastructure files.
// Then it prepares the tools and loads the environment. overwrite lets the generate step replace existing files.
// blueprintURL is an optional OCI URL or local .tar.gz path. It returns an error when a step fails.
func (p *Project) Initialize(overwrite bool, blueprintURL ...string) error {
	p.EnsureWorkstation()
	if p.Workstation != nil {
		if err := p.Workstation.Prepare(); err != nil {
			return werror.Wrap(err, "failed to prepare workstation")
		}
		if p.Workstation.ContainerRuntime != nil {
			if err := p.Workstation.ContainerRuntime.WriteConfig(); err != nil {
				return werror.Wrap(err, "failed to write container runtime config")
			}
		}
	}

	if err := p.configHandler.GenerateContextID(); err != nil {
		return werror.Wrap(err, "failed to generate context ID")
	}

	if p.keepSourcePins {
		if err := p.prepareClusterLookup(); err != nil {
			return err
		}
	}

	if err := p.Composer.BlueprintHandler.LoadBlueprint(blueprintURL...); err != nil {
		var reqErr *blueprint.RequirementsError
		if errors.As(err, &reqErr) {
			return err
		}
		return werror.Wrap(err, "failed to load blueprint data")
	}

	if err := p.Runtime.SaveConfig(overwrite); err != nil {
		return werror.Wrap(err, "failed to save config")
	}

	if err := p.Composer.Generate(overwrite); err != nil {
		return werror.Wrap(err, "failed to generate infrastructure")
	}

	if !p.keepSourcePins {
		if err := p.Runtime.PrepareToolsFor(p.requiredTools()); err != nil {
			return err
		}
	}

	if err := p.Runtime.LoadEnvironment(true); err != nil {
		return werror.Wrap(err, "failed to load environment")
	}

	return nil
}

// Up generates the blueprint, starts the workstation when it exists and runs the provisioner.
// Before the provisioner runs, it restores the host route to a cluster that holds the Terraform state.
// It returns the blueprint, a halt flag and an error. The halt flag is true when an apply hook stops the run cleanly,
// or when the host route needs a privileged step. The caller then shows the deferred work and exits without an error.
func (p *Project) Up(ctx context.Context) (*blueprintv1alpha1.Blueprint, bool, error) {
	blueprint := p.Composer.BlueprintHandler.Generate()
	if blueprint == nil {
		return nil, false, fmt.Errorf("blueprint not loaded")
	}
	onApply, err := p.prepareWorkstationForApply(ctx, blueprint)
	if err != nil {
		return nil, false, err
	}
	if p.Workstation != nil {
		reachable, err := p.Workstation.RestoreClusterRoute(ctx)
		if err != nil {
			return nil, false, werror.Wrap(err, "error restoring host route")
		}
		if !reachable {
			return blueprint, true, nil
		}
	}
	var hooks []func(context.Context, string) (bool, error)
	if onApply != nil {
		hooks = []func(context.Context, string) (bool, error){onApply}
	}
	halted, err := p.Provisioner.Up(ctx, blueprint, hooks...)
	if err != nil {
		if p.Workstation != nil {
			err = p.Workstation.AnnotateApplyError(err)
		}
		return nil, false, werror.Wrap(err, "error starting infrastructure")
	}
	return blueprint, halted, nil
}

// Bootstrap is the first run of Up. It calls confirm with a blueprint summary before it starts the workstation.
// When the operator declines, no privileged work or terraform work runs.
// The provisioner applies with a local backend and then migrates the state to the configured backend.
// It returns the blueprint, an applied flag, a halt flag and an error. applied is false when confirm declines.
func (p *Project) Bootstrap(ctx context.Context, confirm provisioner.BootstrapConfirmFn) (*blueprintv1alpha1.Blueprint, bool, bool, error) {
	blueprint := p.Composer.BlueprintHandler.Generate()
	if blueprint == nil {
		return nil, false, false, fmt.Errorf("blueprint not loaded")
	}

	if confirm != nil {
		backendType := p.configHandler.GetTerraformBackendType()
		summary := provisioner.BuildBootstrapSummary(blueprint, p.contextName, backendType)
		if !confirm(summary) {
			return blueprint, false, false, nil
		}
	}

	onApply, err := p.prepareWorkstationForApply(ctx, blueprint)
	if err != nil {
		return nil, false, false, err
	}
	var hooks []func(context.Context, string) (bool, error)
	if onApply != nil {
		hooks = []func(context.Context, string) (bool, error){onApply}
	}
	halted, err := p.Provisioner.Bootstrap(ctx, blueprint, hooks...)
	if err != nil {
		if p.Workstation != nil {
			err = p.Workstation.AnnotateApplyError(err)
		}
		return nil, false, false, werror.Wrap(err, "error starting infrastructure")
	}
	return blueprint, true, halted, nil
}

// PlanRun builds the run plan for --to and --continue and gives it to the provisioner for the next Up.
// It returns nil when both are unset. It runs before any work starts, so a bad --to value or a
// missing record fails before the workstation starts or the config changes.
func (p *Project) PlanRun(command, to string, continuing bool) (*provisioner.RunPlan, error) {
	if to == "" && !continuing {
		return nil, nil
	}
	blueprint := p.Composer.BlueprintHandler.Generate()
	if blueprint == nil {
		return nil, fmt.Errorf("blueprint not loaded")
	}
	return p.Provisioner.PlanRun(blueprint, command, to, continuing)
}

// PerformCleanup removes the artifacts of the context. It cleans the config state and removes
// the .kube and .talos directories under contexts/<context>. It removes the contents of
// .windsor/contexts/<context>, but keeps workstation.yaml. It returns an error if a step fails.
// When .windsor/contexts/<context> is a file, the error has a remediation hint.
func (p *Project) PerformCleanup() error {
	if err := p.configHandler.Clean(); err != nil {
		return werror.Wrap(err, "error cleaning up context specific artifacts")
	}

	configRoot, err := p.configHandler.GetConfigRoot()
	if err != nil {
		return werror.Wrap(err, "error getting config root")
	}
	for _, dir := range []string{".kube", ".talos"} {
		if err := p.shims.RemoveAll(filepath.Join(configRoot, dir)); err != nil {
			return werror.Wrap(err, "error deleting %s", dir)
		}
	}

	contextDir := filepath.Join(p.projectRoot, ".windsor", "contexts", p.contextName)
	info, err := p.shims.Stat(contextDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return werror.Wrap(err, "error reading .windsor/contexts/%s", p.contextName)
	}
	if !info.IsDir() {
		return werror.New(fmt.Sprintf("error reading .windsor/contexts/%s: not a directory", p.contextName), fmt.Sprintf("Remove the file .windsor/contexts/%s, then run the command again.", p.contextName), nil)
	}
	entries, err := p.shims.ReadDir(contextDir)
	if err != nil {
		return werror.Wrap(err, "error reading .windsor/contexts/%s", p.contextName)
	}
	for _, entry := range entries {
		if entry.Name() == "workstation.yaml" {
			continue
		}
		if err := p.shims.RemoveAll(filepath.Join(contextDir, entry.Name())); err != nil {
			return werror.Wrap(err, "error deleting %s", entry.Name())
		}
	}

	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// requiredTools returns the tool families that Initialize checks.
func (p *Project) requiredTools() tools.Requirements {
	if p.toolRequirements != nil {
		return *p.toolRequirements
	}
	return tools.AllRequirements()
}

// prepareClusterLookup gives the blueprint handler a digest lookup that reads the cluster.
// It prepares the tools and loads the environment first, so the kubeconfig and its credentials are in place.
// It turns on digest pinning, so the first blueprint load pulls the digest of each source and never its tag.
func (p *Project) prepareClusterLookup() error {
	if err := p.Runtime.PrepareToolsFor(p.requiredTools()); err != nil {
		return err
	}
	if err := p.Runtime.LoadEnvironment(true); err != nil {
		return werror.Wrap(err, "failed to load environment")
	}
	handler := p.Composer.BlueprintHandler
	handler.SetPinSourceDigests(true)
	handler.SetSourceDigestLookup(p.Provisioner.SourceDigestInCluster)
	return nil
}

// prepareWorkstationForApply starts the workstation and registers its post-apply hook on the provisioner.
// It returns the apply hook of the workstation, or nil when no workstation exists.
// Workstation start can write DNS resolver files and ask for sudo.
func (p *Project) prepareWorkstationForApply(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint) (func(context.Context, string) (bool, error), error) {
	p.EnsureWorkstation()
	if p.Workstation == nil {
		return nil, nil
	}
	p.Workstation.PrepareForUp(blueprint)
	if err := p.Workstation.Up(ctx); err != nil {
		return nil, werror.Wrap(err, "error starting workstation")
	}
	onApply := p.Workstation.MakeApplyHook()
	if postApply := p.Workstation.MakePostApplyHook(); postApply != nil {
		p.Provisioner.OnTerraformPostApply(postApply)
	}
	return onApply, nil
}
