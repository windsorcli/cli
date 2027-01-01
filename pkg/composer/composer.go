// The Composer is the top-level coordinator of the blueprint, artifact and terraform resources.
// It provides the bundle, push and generate operations for a project.
// It also writes the local .gitignore files that keep the Windsor folders out of version control.

package composer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/composer/terraform"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// The Composer package provides high-level resource management functionality
// for artifact, blueprint, and terraform operations. It consolidates the creation
// and management of these core resources, providing a unified interface for
// resource lifecycle operations across the Windsor CLI.

// =============================================================================
// Types
// =============================================================================

// Composer holds the execution context for resource operations.
// It includes all resource-specific dependencies and core runtime dependencies.
type Composer struct {
	configHandler config.ConfigHandler
	shell         shell.Shell
	evaluator     evaluator.ExpressionEvaluator
	projectRoot   string
	baseRel       string
	configRoot    string
	templateRoot  string
	contextName   string
	shims         *Shims

	// builder is the ArtifactBuilder when it is an artifact.ArtifactBuilder, and nil for another type.
	builder *artifact.ArtifactBuilder

	// Resource-specific dependencies
	ArtifactBuilder   artifact.Artifact
	BlueprintHandler  blueprint.BlueprintHandler
	TerraformResolver terraform.ModuleResolver
}

// =============================================================================
// Constructor
// =============================================================================

// NewComposer creates and initializes a new Composer instance with the provided execution context.
// It sets up all required resource handlers—artifact builder, blueprint handler, and terraform resolver.
// If overrides are provided, any non-nil component in the override Composer will be used instead of creating a default.
// It gives an ArtifactBuilder the inventory BOM writer, so a bundle holds the CycloneDX BOM of its artifact tags and sources.
// Panics if runtime or any required dependencies are nil.
func NewComposer(rt *runtime.Runtime, opts ...*Composer) *Composer {
	if rt == nil {
		panic("runtime is required")
	}
	if rt.ConfigHandler == nil {
		panic("config handler is required on runtime")
	}
	if rt.Shell == nil {
		panic("shell is required on runtime")
	}
	if rt.Evaluator == nil {
		panic("evaluator is required on runtime")
	}

	composer := &Composer{
		configHandler: rt.ConfigHandler,
		shell:         rt.Shell,
		evaluator:     rt.Evaluator,
		projectRoot:   rt.ProjectRoot,
		baseRel:       rt.BaseRel(),
		configRoot:    rt.ConfigRoot,
		templateRoot:  rt.TemplateRoot,
		contextName:   rt.ContextName,
		shims:         NewShims(),
	}

	if len(opts) > 0 && opts[0] != nil {
		overrides := opts[0]
		if overrides.ArtifactBuilder != nil {
			composer.ArtifactBuilder = overrides.ArtifactBuilder
		}
		if overrides.BlueprintHandler != nil {
			composer.BlueprintHandler = overrides.BlueprintHandler
		}
		if overrides.TerraformResolver != nil {
			composer.TerraformResolver = overrides.TerraformResolver
		}
	}

	if composer.ArtifactBuilder == nil {
		composer.ArtifactBuilder = artifact.NewArtifactBuilder(rt)
	}
	if builder, ok := composer.ArtifactBuilder.(*artifact.ArtifactBuilder); ok {
		composer.builder = builder
		builder.SetBOMWriter(inventory.BundleBOMWriter(builder, inventory.NewRegistryDigests(builder.RegistryClient())))
	}

	if composer.BlueprintHandler == nil {
		composer.BlueprintHandler = blueprint.NewBlueprintHandler(rt, composer.ArtifactBuilder)
	}

	if composer.TerraformResolver == nil {
		composer.TerraformResolver = terraform.NewCompositeModuleResolver(rt, composer.BlueprintHandler, composer.ArtifactBuilder)
	}

	return composer
}

// originalRegistriesNotice tells the user that the command does not read from the mirrors of the context.
const originalRegistriesNotice = "Reading from the original registries. " +
	"This command does not use the mirrors in `registries`."

// =============================================================================
// Public Functions
// =============================================================================

// LoadBlueprintIfTerraformProject composes the blueprint when terraform is enabled and the
// project has terraform components. It skips composition otherwise. A component's inputs
// can reference another component's output through terraform_output(...). Callers that load
// environment variables must run this first. A context without a blueprint composes as empty,
// because env and exec need only its env vars. opts overrides the constructed Composer's
// dependencies, the same as NewComposer.
func LoadBlueprintIfTerraformProject(rt *runtime.Runtime, skipValidation bool, opts ...*Composer) error {
	if !rt.ConfigHandler.GetBool("terraform.enabled", true) {
		return nil
	}
	if !rt.TerraformProvider.IsInTerraformProject() {
		return nil
	}

	comp := NewComposer(rt, opts...)
	comp.BlueprintHandler.SetSkipValidation(skipValidation)
	comp.BlueprintHandler.SetAllowUninitialized(true)
	return comp.BlueprintHandler.LoadBlueprint()
}

// =============================================================================
// Public Methods
// =============================================================================

// UseOriginalRegistries makes the composer use no mirror and no cached artifact from a mirror.
// It trusts the CAs in pki.trusted_cas only in a trusted directory. It does not change the config of the command.
// It returns one line for the user when the context sets a mirror, and one for each setting that it cannot use.
// Call it before the composer reads an artifact.
func (r *Composer) UseOriginalRegistries() []string {
	var notices []string
	settings, err := config.LoadRegistrySettings(r.shell, r.contextName)
	if err != nil {
		notices = append(notices, fmt.Sprintf("warning: cannot read the registry settings of context %s: %v", r.contextName, err))
	}
	if settings.Mirrors.Any() {
		notices = append(notices, originalRegistriesNotice)
	}
	if len(settings.TrustedCAs) > 0 && r.shell.CheckTrustedDirectory() != nil {
		settings.TrustedCAs = nil
		notices = append(notices, "warning: pki.trusted_cas is not used, because this directory is not trusted. Run windsor init to trust it.")
	}
	if r.builder != nil {
		r.builder.UseOriginalRegistries(settings.TrustedCAs)
	}
	return notices
}

// SaveLayout saves the images and the blueprints of result in an OCI image layout in directory.
// architecture is the CPU type of the cluster, such as amd64, or airgap.ArchitectureAll. SaveLayout does not save the charts.
// Call UseOriginalRegistries first, and then make result. SaveLayout returns an error without that call.
// The root windsor.yaml is at the project root, not the base path, and it can pin a digest for the context.
func (r *Composer) SaveLayout(
	ctx context.Context, result *inventory.Result, directory, architecture string,
) ([]airgap.Artifact, error) {
	if r.builder == nil || !r.builder.UsesOriginalRegistries() {
		return nil, werror.Errorf("the composer does not read from the original registries")
	}
	base := filepath.Join(r.projectRoot, filepath.FromSlash(r.baseRel))
	return airgap.NewLayoutWriter(r.builder.RegistryClient()).Save(ctx, airgap.LayoutRequest{
		Inventory:    result,
		Directory:    directory,
		Architecture: architecture,
		ProjectPaths: []string{
			filepath.Join(r.projectRoot, "windsor.yaml"),
			r.configRoot, r.templateRoot, filepath.Join(base, "kustomize"), filepath.Join(base, "terraform"),
		},
	})
}

// ChooseArchitecture returns the CPU type for an air gap bundle of the context. flag is the value of --arch,
// or empty for the default of the platform.
func (r *Composer) ChooseArchitecture(flag string) (airgap.Choice, error) {
	values, err := r.configHandler.GetContextValues()
	if err != nil {
		return airgap.Choice{}, werror.Wrap(err, "failed to read the values of the context")
	}
	return airgap.ChooseArchitecture(flag, r.configHandler.GetString("platform"), values, goruntime.GOARCH)
}

// BundleAirGap writes an air gap bundle with the artifacts of result to directory.
// It has the conditions of SaveLayout: call UseOriginalRegistries first, and then make result.
func (r *Composer) BundleAirGap(
	ctx context.Context, result *inventory.Result, directory string, choice airgap.Choice,
) (*airgap.Bundle, error) {
	return airgap.WriteBundle(ctx, airgap.BundleRequest{
		Inventory:  result,
		Directory:  directory,
		Choice:     choice,
		Platform:   r.configHandler.GetString("platform"),
		CLIVersion: constants.Version,
		Built:      time.Now(),
	}, func(ctx context.Context, layout string) ([]airgap.Artifact, error) {
		return r.SaveLayout(ctx, result, layout, choice.Architecture)
	})
}

// Bundle writes an artifact of the project templates, kustomize files, and terraform files to outputPath.
// The tag sets the artifact name and version. It returns the path of the artifact.
func (r *Composer) Bundle(outputPath, tag string) (string, error) {
	actualOutputPath, err := r.ArtifactBuilder.Write(outputPath, tag)
	if err != nil {
		return "", werror.Wrap(err, "failed to create artifact bundle")
	}

	return actualOutputPath, nil
}

// CheckBundle composes the blueprint and returns warnings for kustomization paths and components that
// the project lacks, for kustomize directories under contexts/ that no kustomization can reach, and for
// project files that a ConfigMap pattern reads but the bundle does not include. The misplaced-directory
// warnings need no composition. A composition error ends the check and is returned as composeErr,
// because a context without values can fail to compose.
func (r *Composer) CheckBundle() (warnings []string, composeErr error) {
	basePrefix := r.baseRel
	for _, dir := range kubernetes.FindMisplacedKustomizeDirs(r.projectRoot, basePrefix) {
		warnings = append(warnings, kubernetes.MisplacedKustomizeMessage(dir, basePrefix))
	}

	r.BlueprintHandler.SetSkipValidation(true)
	r.BlueprintHandler.SetAllowUninitialized(true)
	if err := r.BlueprintHandler.LoadBlueprint(); err != nil {
		return warnings, err
	}
	bp := r.BlueprintHandler.Generate()
	if bp == nil {
		return warnings, nil
	}
	problems, _ := kubernetes.CheckKustomizePaths(bp, r.projectRoot, basePrefix)
	problems = append(problems, blueprint.ProjectFileWarnings(bp)...)
	return append(problems, warnings...), nil
}

// Push bundles the project files and pushes the artifact to registryURL.
// registryURL can be registry.com/repo:tag, registry.com/repo, or oci://registry.com/repo:tag.
// It returns the registry URL with the repository and the tag.
func (r *Composer) Push(registryURL string) (string, error) {
	registryBase, repoName, tag, err := artifact.ParseRegistryURL(registryURL)
	if err != nil {
		return "", werror.Wrap(err, "failed to parse registry URL")
	}

	if err := r.ArtifactBuilder.Bundle(); err != nil {
		return "", werror.Wrap(err, "failed to bundle artifacts")
	}

	if err := r.ArtifactBuilder.Push(registryBase, repoName, tag); err != nil {
		return "", werror.Wrap(err, "failed to push artifact")
	}

	resultURL := fmt.Sprintf("%s/%s", registryBase, repoName)
	if tag != "" {
		resultURL = fmt.Sprintf("%s:%s", resultURL, tag)
	}

	return resultURL, nil
}

// Generate writes the blueprint files, processes the terraform modules, and writes the local .gitignore files.
// When terraform is enabled, it also generates the tfvars files. If overwrite is true, it replaces the existing blueprint files.
// It stops at the first error.
func (r *Composer) Generate(overwrite ...bool) error {
	shouldOverwrite := false
	if len(overwrite) > 0 {
		shouldOverwrite = overwrite[0]
	}

	if err := r.BlueprintHandler.Write(shouldOverwrite); err != nil {
		return werror.Wrap(err, "failed to write blueprint files")
	}

	if err := r.TerraformResolver.ProcessModules(); err != nil {
		return werror.Wrap(err, "failed to process terraform modules")
	}

	if err := r.writeLocalGitignores(); err != nil {
		return werror.Wrap(err, "failed to write local gitignores")
	}

	if r.configHandler.GetBool("terraform.enabled", true) {
		if err := r.TerraformResolver.GenerateTfvars(shouldOverwrite); err != nil {
			return werror.Wrap(err, "failed to generate terraform files")
		}
	}

	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// windsorMarkerContent is written to .gitignore inside Windsor-owned folders
// (.windsor/, .volumes/). The pattern ignores every file in the folder including
// the .gitignore itself, which keeps the folder invisible to `git status` so
// users never have to commit Windsor-managed scaffolding.
const windsorMarkerContent = "*\n"

// contextIgnoreContent is written to contexts/<ctx>/.gitignore to keep
// per-context credential and state directories out of version control. The
// secrets.yaml, secrets.yml, secrets.enc.yaml, and secrets.enc.yml files stay
// tracked. Windsor loads only SOPS-encrypted secrets files, so each one is safe to commit.
const contextIgnoreContent = ".kube/\n.talos/\n.omni/\n.aws/\n.azure/\n.gcp/\n.vsphere/\n.env\n"

// writeLocalGitignores writes a .gitignore file in each Windsor folder, so Windsor does not change the project .gitignore.
// It creates .windsor/ if necessary. It skips .volumes/ and the current context folder if they do not exist.
// It writes only into the current context folder, so other folders under contexts/ stay unchanged.
// It does not change an existing .windsor/ or .volumes/ .gitignore, and it merges the entries into the context .gitignore.
func (r *Composer) writeLocalGitignores() error {
	windsorDir := filepath.Join(r.projectRoot, ".windsor")
	if err := r.shims.MkdirAll(windsorDir, 0750); err != nil {
		return werror.Wrap(err, "failed to ensure .windsor directory")
	}
	if err := r.writeIfMissing(filepath.Join(windsorDir, ".gitignore"), windsorMarkerContent); err != nil {
		return werror.Wrap(err, "failed to write .windsor/.gitignore")
	}

	volumesDir := filepath.Join(r.projectRoot, ".volumes")
	if _, err := r.shims.Stat(volumesDir); err == nil {
		if err := r.writeIfMissing(filepath.Join(volumesDir, ".gitignore"), windsorMarkerContent); err != nil {
			return werror.Wrap(err, "failed to write .volumes/.gitignore")
		}
	} else if !os.IsNotExist(err) {
		return werror.Wrap(err, "failed to stat .volumes")
	}

	if _, err := r.shims.Stat(r.configRoot); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return werror.Wrap(err, "failed to stat context directory")
	}
	if err := r.writeOrMergeContextIgnore(filepath.Join(r.configRoot, ".gitignore"), contextIgnoreContent); err != nil {
		return werror.Wrap(err, "failed to write %s", filepath.Join(r.configRoot, ".gitignore"))
	}
	return nil
}

// writeOrMergeContextIgnore writes desired's content fresh when target is
// missing, or appends any of desired's lines that a pre-existing target lacks
// (preserving the file's other content) so a contextIgnoreContent addition
// still reaches contexts created by an earlier CLI version. It removes no line.
func (r *Composer) writeOrMergeContextIgnore(target, desired string) error {
	if err := r.writeIfMissing(target, desired); err != nil {
		return err
	}

	// #nosec G304 - target is the current context folder, not user-supplied
	existing, err := r.shims.ReadFile(target)
	if err != nil {
		return err
	}

	present := make(map[string]bool)
	for _, line := range strings.Split(string(existing), "\n") {
		present[strings.TrimSpace(line)] = true
	}

	var missing strings.Builder
	for _, line := range strings.Split(strings.TrimRight(desired, "\n"), "\n") {
		if line != "" && !present[line] {
			missing.WriteString(line)
			missing.WriteString("\n")
		}
	}
	if missing.Len() == 0 {
		return nil
	}

	content := string(existing)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += missing.String()

	// #nosec G306 G703 - .gitignore files use standard 0644 permissions; target is
	// the current context folder, not user-supplied
	return r.shims.WriteFile(target, []byte(content), 0644)
}

// writeIfMissing writes content to path with 0644 perms only when the file
// does not yet exist. Existing files are left untouched.
func (r *Composer) writeIfMissing(path, content string) error {
	if _, err := r.shims.Stat(path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	// #nosec G306 - .gitignore files use standard 0644 permissions
	return r.shims.WriteFile(path, []byte(content), 0644)
}
