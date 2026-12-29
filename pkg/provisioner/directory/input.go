// The input of a run from a directory
// It reads the files of the directory and checks them before the first request.
// A secret value never becomes part of an error.

package directory

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/fluxcd/pkg/apis/kustomize"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/clientcmd"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	runtimegit "github.com/windsorcli/cli/pkg/runtime/git"
)

// =============================================================================
// Constants
// =============================================================================

// ociScheme starts the URL of an OCI source.
const ociScheme = "oci://"

// maxInputSize limits each file that the run reads.
const maxInputSize = 64 << 20

// digestPattern matches an OCI digest.
var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// namePattern matches the name of a source and of a Kustomization.
var namePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)

// =============================================================================
// Types
// =============================================================================

// claim is one object that windsor places in a namespace.
type claim struct {
	kind, namespace, name string
}

// claims are the objects that the input places.
type claims map[claim]bool

// request is the checked input of one run.
type request struct {
	input          outcomev1.Input
	secrets        []outcomev1.Secret
	digest         string
	kubeconfig     string
	sources        []blueprintv1alpha1.Source
	kustomizations []blueprintv1alpha1.Kustomization
	deleteTimeouts map[string]time.Duration
}

// =============================================================================
// Constructor
// =============================================================================

// readRequest reads and checks the input directory. It registers each secret value in the masker
// before it checks the rest.
func readRequest(dir string, mask *masker) (*request, *failure) {
	rawInput, failed := readFile(dir, outcomev1.InputFile, true)
	if failed != nil {
		return nil, failed
	}
	rawSecrets, failed := readFile(dir, outcomev1.SecretsFile, false)
	if failed != nil {
		return nil, failed
	}

	r := &request{deleteTimeouts: map[string]time.Duration{}}
	var secrets outcomev1.Secrets
	if rawSecrets != nil {
		if err := json.Unmarshal(rawSecrets, &secrets); err != nil {
			return nil, invalid("%s is not valid JSON for this schema.", outcomev1.SecretsFile)
		}
		registerSecrets(mask, secrets.Secrets)
		r.secrets = secrets.Secrets
	}
	if err := json.Unmarshal(rawInput, &r.input); err != nil {
		return nil, invalid("%s is not valid JSON for this schema: %s", outcomev1.InputFile, oneLine(err))
	}
	if r.input.SchemaVersion != outcomev1.SchemaVersion {
		return nil, invalid(
			"%s has the schema version %d, but this version of windsor reads the schema version %d.",
			outcomev1.InputFile,
			r.input.SchemaVersion,
			outcomev1.SchemaVersion,
		)
	}
	if r.input.Context.Name == "" || r.input.Context.ID == "" {
		return nil, invalid("%s has no context name or no context ID.", outcomev1.InputFile)
	}
	for _, value := range []string{r.input.Context.Name, r.input.Context.ID} {
		if len(validation.IsValidLabelValue(value)) != 0 {
			return nil, invalid("The context has the name or ID %q, which Kubernetes does not accept as a label value.", value)
		}
	}
	if r.input.Context.GitopsNamespace == "" {
		r.input.Context.GitopsNamespace = outcomev1.DefaultGitopsNamespace
	}
	if rawSecrets != nil {
		if secrets.SchemaVersion != outcomev1.SchemaVersion {
			return nil, invalid(
				"%s has the schema version %d, but this version of windsor reads the schema version %d.",
				outcomev1.SecretsFile,
				secrets.SchemaVersion,
				outcomev1.SchemaVersion,
			)
		}
		if len(secrets.Salt) != outcomev1.SaltSize {
			return nil, invalid("The salt in %s does not have %d bytes.", outcomev1.SecretsFile, outcomev1.SaltSize)
		}
	}
	for _, check := range []func() *failure{r.checkSources, r.checkKustomizations, r.checkPlaced} {
		if failed := check(); failed != nil {
			return nil, failed
		}
	}

	digest, err := outcomev1.InputDigest(rawInput, rawSecrets)
	if err != nil {
		return nil, invalid("windsor cannot make the digest of the input.")
	}
	r.digest = digest
	r.kubeconfig = filepath.Join(dir, outcomev1.KubeconfigFile)
	if info, err := os.Stat(r.kubeconfig); err != nil || info.IsDir() {
		return nil, invalid("The input directory has no %s file.", outcomev1.KubeconfigFile)
	}
	if config, err := clientcmd.LoadFromFile(r.kubeconfig); err != nil || clientcmd.ConfirmUsable(*config, "") != nil {
		return nil, invalid("The %s file is not valid.", outcomev1.KubeconfigFile)
	}
	return r, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// checkSources checks each source and converts it.
func (r *request) checkSources() *failure {
	seen := map[string]bool{}
	for _, source := range r.input.Blueprint.Sources {
		if !namePattern.MatchString(source.Name) {
			return invalid("The input has a source with the name %q, which is not valid.", source.Name)
		}
		if seen[source.Name] {
			return invalid("The input has two sources with the name %s.", source.Name)
		}
		seen[source.Name] = true
		if source.URL == "" {
			return invalid("The source %s has no URL.", source.Name)
		}
		if _, err := url.Parse(runtimegit.NormalizeRemoteURL(source.URL)); err != nil {
			return invalid("The URL of the source %s is not valid.", source.Name)
		}
		if hasPassword(source.URL) {
			return invalid(
				"The URL of the source %s has a user and a password, which must be in the Secret that secretName names.",
				source.Name,
			)
		}
		if strings.HasPrefix(source.URL, ociScheme) {
			if source.Digest == "" {
				return invalid("The OCI source %s has no digest.", source.Name)
			}
			if !digestPattern.MatchString(source.Digest) {
				return invalid("The OCI source %s has a digest that is not a sha256 digest.", source.Name)
			}
			if _, inURL, found := strings.Cut(source.URL, "@"); found && inURL != source.Digest {
				return invalid("The OCI source %s has another digest in its URL than in its digest field.", source.Name)
			}
		}
		converted := blueprintv1alpha1.Source{
			Name:       source.Name,
			Url:        source.URL,
			Digest:     source.Digest,
			SecretName: source.SecretName,
			PathPrefix: source.PathPrefix,
		}
		if source.Ref != nil {
			converted.Ref = blueprintv1alpha1.Reference{
				Branch: source.Ref.Branch,
				Tag:    source.Ref.Tag,
				SemVer: source.Ref.SemVer,
				Name:   source.Ref.Name,
				Commit: source.Ref.Commit,
			}
		}
		r.sources = append(r.sources, converted)
	}
	return nil
}

// checkKustomizations checks each Kustomization and converts it.
func (r *request) checkKustomizations() *failure {
	sources := map[string]bool{}
	for _, source := range r.sources {
		sources[source.Name] = true
	}
	seen := map[string]bool{}
	for _, kustomization := range r.input.Blueprint.Kustomize {
		if !namePattern.MatchString(kustomization.Name) {
			return invalid("The input has a Kustomization with the name %q, which is not valid.", kustomization.Name)
		}
		if seen[kustomization.Name] {
			return invalid("The input has two Kustomizations with the name %s.", kustomization.Name)
		}
		seen[kustomization.Name] = true
		if !sources[kustomization.Source] {
			return invalid(
				"The Kustomization %s has the source %q, which the blueprint does not have.",
				kustomization.Name,
				kustomization.Source,
			)
		}
		converted, failed := r.convert(kustomization)
		if failed != nil {
			return failed
		}
		r.kustomizations = append(r.kustomizations, *converted)
	}
	return nil
}

// checkPlaced checks the Secrets and the ConfigMaps that windsor places in namespaces.
func (r *request) checkPlaced() *failure {
	names := map[string]bool{}
	for _, kustomization := range r.kustomizations {
		names[kustomization.Name] = true
	}
	claimed := claims{}
	gitops := r.input.Context.GitopsNamespace
	for name := range r.input.Blueprint.ConfigMaps {
		claimed[claim{"ConfigMap", gitops, name}] = true
	}
	for _, secret := range r.secrets {
		if !names[secret.Kustomization] {
			return invalid(
				"The Secret %s is for the Kustomization %q, which the blueprint does not have.",
				secret.Name,
				secret.Kustomization,
			)
		}
		if failed := claimed.add("Secret", secret.Name, secret.Kustomization, secret.Namespaces); failed != nil {
			return failed
		}
		if _, _, err := kubernetes.SecretTypeAndData(secret.Data); err != nil {
			return invalid(
				"The data of the Secret %s for the Kustomization %s is not valid for its type.",
				secret.Name,
				secret.Kustomization,
			)
		}
	}
	for _, kustomization := range r.input.Blueprint.Kustomize {
		for _, name := range sortedKeys(kustomization.ConfigMaps) {
			if failed := claimed.add(
				"ConfigMap",
				name,
				kustomization.Name,
				kustomization.ConfigMaps[name].Namespaces,
			); failed != nil {
				return failed
			}
		}
	}
	for _, previous := range r.input.PreviousSecrets {
		if previous.Name == "" || previous.Namespace == "" {
			return invalid("previousSecrets has an entry without a name or a namespace.")
		}
	}
	return nil
}

// add records the namespaces of a placed object. Two Kustomizations cannot have the same object. Only one
// can leave out the namespaces of a name, because the plan does not record the Kustomization of an object.
func (c claims) add(kind, name, owner string, namespaces []string) *failure {
	if name == "" {
		return invalid("The Kustomization %s has a %s without a name.", owner, kind)
	}
	if len(namespaces) == 0 {
		at := claim{kind, "", name}
		if c[at] {
			return invalid("The input has the %s %s more than one time without namespaces. Set its namespaces.", kind, name)
		}
		c[at] = true
	}
	for _, namespace := range slices.Compact(slices.Sorted(slices.Values(namespaces))) {
		at := claim{kind, namespace, name}
		if c[at] {
			return invalid("Two Kustomizations have the %s %s in the namespace %s.", kind, name, namespace)
		}
		c[at] = true
	}
	return nil
}

// login returns the registry login that the input places in the Flux namespace. The plan uses it because
// the cluster gets the Secret only at the apply.
func (r *request) login(name string) ([]byte, bool) {
	for _, secret := range r.secrets {
		if secret.Name == name && slices.Contains(secret.Namespaces, r.input.Context.GitopsNamespace) {
			_, data, err := kubernetes.SecretTypeAndData(secret.Data)
			return []byte(data[dockerConfigKey]), err == nil
		}
	}
	return nil, false
}

// convert returns a Kustomization as the type that builds the Flux object. It keeps the delete timeout.
func (r *request) convert(k outcomev1.BlueprintKustomization) (*blueprintv1alpha1.Kustomization, *failure) {
	converted := &blueprintv1alpha1.Kustomization{
		Name:            k.Name,
		Source:          k.Source,
		Path:            k.Path,
		Namespace:       k.Namespace,
		TargetNamespace: k.TargetNamespace,
		DependsOn:       k.DependsOn,
		Wait:            k.Wait,
		Force:           k.Force,
		Prune:           k.Prune,
		Components:      k.Components,
		Substitutions:   k.Substitutions,
	}
	if k.Destroy != nil {
		converted.Destroy = &blueprintv1alpha1.BoolExpression{Value: k.Destroy}
	}
	for _, setting := range [][2]string{
		{"interval", k.Interval},
		{"retryInterval", k.RetryInterval},
		{"timeout", k.Timeout},
		{"deleteTimeout", k.DeleteTimeout},
	} {
		field, text := setting[0], setting[1]
		if text == "" {
			continue
		}
		duration, err := time.ParseDuration(text)
		if err != nil || duration <= 0 {
			return nil, invalid("The Kustomization %s has the %s %q, which is not a valid duration.", k.Name, field, text)
		}
		value := &blueprintv1alpha1.DurationString{Duration: duration}
		switch field {
		case "interval":
			converted.Interval = value
		case "retryInterval":
			converted.RetryInterval = value
		case "timeout":
			converted.Timeout = value
		case "deleteTimeout":
			r.deleteTimeouts[k.Name] = duration
		}
	}
	for _, patch := range k.Patches {
		if patch.Patch == "" {
			return nil, invalid("The Kustomization %s has an empty patch.", k.Name)
		}
		next := blueprintv1alpha1.BlueprintPatch{Patch: patch.Patch}
		if patch.Target != nil {
			next.Target = &kustomize.Selector{
				Kind:      patch.Target.Kind,
				Name:      patch.Target.Name,
				Namespace: patch.Target.Namespace,
			}
		}
		converted.Patches = append(converted.Patches, next)
	}
	for _, expr := range k.HealthCheckExprs {
		converted.HealthCheckExprs = append(converted.HealthCheckExprs, blueprintv1alpha1.HealthCheckExpr(expr))
	}
	for _, check := range k.HealthChecks {
		converted.HealthChecks = append(converted.HealthChecks, blueprintv1alpha1.HealthCheckRef(check))
	}
	if k.Decryption != nil {
		converted.Decryption = &blueprintv1alpha1.Decryption{Provider: k.Decryption.Provider}
		if k.Decryption.SecretRef != nil {
			converted.Decryption.SecretRef = &blueprintv1alpha1.DecryptionSecretRef{Name: k.Decryption.SecretRef.Name}
		}
	}
	return converted, nil
}

// namespaceOf returns the namespace of the Flux Kustomization.
func (r *request) namespaceOf(k *blueprintv1alpha1.Kustomization) string {
	if k.Namespace != "" {
		return k.Namespace
	}
	return r.input.Context.GitopsNamespace
}

// outcomeSources returns the sources of the outcome document in the order of the input.
func (r *request) outcomeSources() []outcomev1.Source {
	sources := make([]outcomev1.Source, 0, len(r.sources))
	for _, source := range r.sources {
		entry := outcomev1.Source{Name: source.Name, Type: outcomev1.SourceGit, URL: withoutLogin(source.Url)}
		if strings.HasPrefix(source.Url, ociScheme) {
			entry.Type = outcomev1.SourceOCI
			entry.URL, _, _ = strings.Cut(entry.URL, "@")
			entry.Digest = source.Digest
		} else {
			entry.Ref = firstText(source.Ref.Commit, source.Ref.Name, source.Ref.SemVer, source.Ref.Tag, source.Ref.Branch)
		}
		sources = append(sources, entry)
	}
	return sources
}

// =============================================================================
// Helpers
// =============================================================================

// invalid builds a failure of the class InputInvalid.
func invalid(format string, args ...any) *failure {
	return fail(outcomev1.ClassInputInvalid, format, args...)
}

// readFile reads one file of the input directory. It returns nil when an optional file is absent.
func readFile(dir, name string, required bool) ([]byte, *failure) {
	path := filepath.Join(dir, name)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) && !required {
		return nil, nil
	}
	if err == nil && info.Size() > maxInputSize {
		return nil, invalid("%s is larger than %d bytes.", name, maxInputSize)
	}
	data, err := os.ReadFile(path) // #nosec G304 - the operator names the input directory
	if err != nil {
		return nil, invalid("windsor cannot read %s: %s", name, oneLine(err))
	}
	return data, nil
}

// registerSecrets registers each secret value, and the values that windsor makes from them.
func registerSecrets(mask *masker, secrets []outcomev1.Secret) {
	for _, secret := range secrets {
		for _, value := range secret.Data {
			mask.add(value)
		}
		if _, data, err := kubernetes.SecretTypeAndData(secret.Data); err == nil {
			for _, value := range data {
				mask.add(value)
			}
		}
	}
}

// hasPassword reports whether a URL has a password, or a user for HTTP.
func hasPassword(text string) bool {
	parsed, err := url.Parse(text)
	if err != nil || parsed.User == nil {
		return false
	}
	_, password := parsed.User.Password()
	return password || strings.HasPrefix(parsed.Scheme, "http") || parsed.Scheme == "oci"
}

// withoutLogin returns a URL without its user, its query, and its fragment, which can hold a login.
func withoutLogin(text string) string {
	parsed, err := url.Parse(runtimegit.NormalizeRemoteURL(text))
	if err != nil || (parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == "") {
		return text
	}
	parsed.User, parsed.RawQuery, parsed.Fragment = nil, "", ""
	return parsed.String()
}

// firstText returns the first text that is not empty.
func firstText(texts ...string) string {
	for _, text := range texts {
		if text != "" {
			return text
		}
	}
	return ""
}

// sortedKeys returns the keys of a map in order.
func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
