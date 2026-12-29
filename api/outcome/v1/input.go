// The input types describe the directory that windsor reads with --from.
// They hold a compiled blueprint, so the engine reads no project and no values file.
// The blueprint fields use the JSON names of the Context resource of the controller.

package outcomev1

// =============================================================================
// Constants
// =============================================================================

const (
	// InputFile is the name of the file with the blueprint and the context.
	InputFile = "input.json"

	// SecretsFile is the name of the optional file with the resolved secrets.
	SecretsFile = "secrets.json"

	// KubeconfigFile is the name of the kubeconfig for the cluster.
	KubeconfigFile = "kubeconfig"

	// SaltSize is the number of bytes in the salt of SecretsFile.
	SaltSize = 32
)

// =============================================================================
// Types
// =============================================================================

// Input is the content of InputFile.
type Input struct {
	SchemaVersion   int          `json:"schemaVersion"`
	Context         InputContext `json:"context"`
	Prune           bool         `json:"prune"`
	Blueprint       Blueprint    `json:"blueprint"`
	PreviousSecrets []ObjectName `json:"previousSecrets,omitempty"`
}

// InputContext names the context and the namespace of its Flux objects.
type InputContext struct {
	Name            string `json:"name"`
	ID              string `json:"id"`
	GitopsNamespace string `json:"gitopsNamespace,omitempty"`
}

// Blueprint is a compiled blueprint. Kustomize already holds the CRD layers and the Flux systems.
type Blueprint struct {
	Sources    []BlueprintSource             `json:"sources,omitempty"`
	Kustomize  []BlueprintKustomization      `json:"kustomize,omitempty"`
	ConfigMaps map[string]BlueprintConfigMap `json:"configMaps,omitempty"`
}

// BlueprintSource is one OCI or Git source.
type BlueprintSource struct {
	Name       string              `json:"name"`
	URL        string              `json:"url"`
	Digest     string              `json:"digest,omitempty"`
	Ref        *BlueprintReference `json:"ref,omitempty"`
	SecretName string              `json:"secretName,omitempty"`
	PathPrefix string              `json:"pathPrefix,omitempty"`
}

// BlueprintReference selects a revision of a source.
type BlueprintReference struct {
	Branch string `json:"branch,omitempty"`
	Tag    string `json:"tag,omitempty"`
	SemVer string `json:"semver,omitempty"`
	Name   string `json:"name,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// BlueprintKustomization is one Flux Kustomization. DeleteTimeout limits the wait for its delete.
type BlueprintKustomization struct {
	Name             string                        `json:"name"`
	Source           string                        `json:"source"`
	Path             string                        `json:"path,omitempty"`
	Namespace        string                        `json:"namespace,omitempty"`
	TargetNamespace  string                        `json:"targetNamespace,omitempty"`
	DependsOn        []string                      `json:"dependsOn,omitempty"`
	Interval         string                        `json:"interval,omitempty"`
	RetryInterval    string                        `json:"retryInterval,omitempty"`
	Timeout          string                        `json:"timeout,omitempty"`
	DeleteTimeout    string                        `json:"deleteTimeout,omitempty"`
	Patches          []BlueprintPatch              `json:"patches,omitempty"`
	Wait             *bool                         `json:"wait,omitempty"`
	Force            *bool                         `json:"force,omitempty"`
	Prune            *bool                         `json:"prune,omitempty"`
	Destroy          *bool                         `json:"destroy,omitempty"`
	HealthCheckExprs []BlueprintHealthCheckExpr    `json:"healthCheckExprs,omitempty"`
	HealthChecks     []BlueprintHealthCheck        `json:"healthChecks,omitempty"`
	Components       []string                      `json:"components,omitempty"`
	Substitutions    map[string]string             `json:"substitutions,omitempty"`
	ConfigMaps       map[string]BlueprintConfigMap `json:"configMaps,omitempty"`
	Decryption       *BlueprintDecryption          `json:"decryption,omitempty"`
}

// BlueprintPatch is a kustomize patch and the resources that it changes.
type BlueprintPatch struct {
	Patch  string                `json:"patch"`
	Target *BlueprintPatchTarget `json:"target,omitempty"`
}

// BlueprintPatchTarget selects the resources of a patch.
type BlueprintPatchTarget struct {
	Kind      string `json:"kind,omitempty"`
	Name      string `json:"name,omitempty"`
	Namespace string `json:"namespace,omitempty"`
}

// BlueprintHealthCheckExpr is a set of CEL expressions for the health of a custom resource.
type BlueprintHealthCheckExpr struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Current    string `json:"current"`
	InProgress string `json:"inProgress,omitempty"`
	Failed     string `json:"failed,omitempty"`
}

// BlueprintHealthCheck names an object that Flux waits for.
type BlueprintHealthCheck struct {
	APIVersion string `json:"apiVersion,omitempty"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Namespace  string `json:"namespace,omitempty"`
}

// BlueprintConfigMap is a ConfigMap. A ConfigMap of the blueprint itself has no namespaces.
type BlueprintConfigMap struct {
	Namespaces []string          `json:"namespaces,omitempty"`
	Data       map[string]string `json:"data,omitempty"`
}

// BlueprintDecryption tells Flux how to decrypt the manifests.
type BlueprintDecryption struct {
	Provider  string              `json:"provider"`
	SecretRef *BlueprintSecretRef `json:"secretRef,omitempty"`
}

// BlueprintSecretRef names a Secret in the namespace of the Kustomization.
type BlueprintSecretRef struct {
	Name string `json:"name"`
}

// Secrets is the content of SecretsFile. Salt keys the hashes of the values in the input digest.
type Secrets struct {
	SchemaVersion int      `json:"schemaVersion"`
	Salt          []byte   `json:"salt"`
	Secrets       []Secret `json:"secrets"`
}

// Secret is one Kubernetes Secret with its resolved values.
type Secret struct {
	Name          string            `json:"name"`
	Kustomization string            `json:"kustomization"`
	Namespaces    []string          `json:"namespaces"`
	Data          map[string]string `json:"data"`
}
