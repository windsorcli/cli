// Kubernetes environment for the context: the kubeconfig paths, plus PV_<namespace>_<claim> vars
// that point at local volume directories under .volumes in the project.

package env

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// =============================================================================
// Types
// =============================================================================

// KubeEnvPrinter prints the Kubernetes environment variables of the context.
type KubeEnvPrinter struct {
	BaseEnvPrinter
}

// =============================================================================
// Constructor
// =============================================================================

// NewKubeEnvPrinter returns a KubeEnvPrinter. It panics if shell or configHandler is nil.
func NewKubeEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler) *KubeEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}

	return &KubeEnvPrinter{
		BaseEnvPrinter: *NewBaseEnvPrinter(shell, configHandler),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// GetEnvVars returns the kubeconfig vars and the PV_ vars. The cluster is only queried if a pvc-*
// dir has no PV_ var yet, and a failed query is ignored. Volumes need WINDSOR_PROJECT_ROOT already
// in the environment. With a .volumes dir, every existing PV_* var is passed through as managed.
func (e *KubeEnvPrinter) GetEnvVars() (map[string]string, error) {
	envVars := make(map[string]string)
	configRoot, err := e.configHandler.GetConfigRoot()
	if err != nil {
		return nil, werror.Wrap(err, "error retrieving configuration root directory")
	}
	kubeConfigPath := filepath.Join(configRoot, ".kube", "config")
	envVars["KUBECONFIG"] = kubeConfigPath
	e.SetManagedEnv("KUBECONFIG")
	envVars["KUBE_CONFIG_PATH"] = kubeConfigPath
	e.SetManagedEnv("KUBE_CONFIG_PATH")
	envVars["K8S_AUTH_KUBECONFIG"] = kubeConfigPath
	e.SetManagedEnv("K8S_AUTH_KUBECONFIG")
	envVars["FLUX_SYSTEM_NAMESPACE"] = e.configHandler.GetString("gitops.namespace", constants.DefaultGitopsNamespace)
	e.SetManagedEnv("FLUX_SYSTEM_NAMESPACE")

	projectRoot := e.shims.Getenv("WINDSOR_PROJECT_ROOT")
	if projectRoot == "" {
		return envVars, nil
	}
	absProjectRoot, err := filepath.Abs(projectRoot)
	if err != nil {
		return nil, werror.Wrap(err, "error converting WINDSOR_PROJECT_ROOT to absolute path")
	}
	volumeDir := filepath.Join(absProjectRoot, ".volumes")

	_, err = e.shims.Stat(volumeDir)
	if err != nil {
		if os.IsNotExist(err) {
			return envVars, nil
		}
		return nil, werror.Wrap(err, "error checking volume directory")
	}

	volumeDirs, err := e.shims.ReadDir(volumeDir)
	if err != nil {
		return nil, werror.Wrap(err, "error reading volume directories")
	}

	existingEnvVars := make(map[string]string)
	for _, env := range e.shims.Environ() {
		if strings.HasPrefix(env, "PV_") {
			parts := strings.SplitN(env, "=", 2)
			if len(parts) == 2 {
				existingEnvVars[parts[0]] = parts[1]
				envVars[parts[0]] = parts[1]
				e.SetManagedEnv(parts[0])
			}
		}
	}

	allVolumesAccounted := true
	for _, dir := range volumeDirs {
		if strings.HasPrefix(dir.Name(), "pvc-") {
			found := false
			for _, envVarValue := range existingEnvVars {
				if strings.HasSuffix(dir.Name(), filepath.Base(envVarValue)) {
					found = true
					break
				}
			}
			if !found {
				allVolumesAccounted = false
				break
			}
		}
	}

	if allVolumesAccounted {
		return envVars, nil
	}

	pvcs, err := queryPersistentVolumeClaims(kubeConfigPath)
	if err != nil {
		return envVars, nil
	}

	if pvcs != nil && pvcs.Items != nil {
		for _, dir := range volumeDirs {
			if strings.HasPrefix(dir.Name(), "pvc-") {
				for _, pvc := range pvcs.Items {
					if strings.HasSuffix(dir.Name(), string(pvc.UID)) {
						envVarName := fmt.Sprintf("PV_%s_%s", sanitizeEnvVar(pvc.Namespace), sanitizeEnvVar(pvc.Name))
						if _, exists := existingEnvVars[envVarName]; !exists {
							volumePath := filepath.Join(volumeDir, dir.Name())
							absPath, err := filepath.Abs(volumePath)
							if err != nil {
								return nil, werror.Wrap(err, "error converting volume path to absolute")
							}
							envVars[envVarName] = absPath
							e.SetManagedEnv(envVarName)
						}
						break
					}
				}
			}
		}
	}

	return envVars, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// sanitizeEnvVar makes input usable in a variable name: upper case, anything outside A-Z, 0-9 and _
// replaced with _, then leading and trailing underscores trimmed.
func sanitizeEnvVar(input string) string {
	trimmed := strings.TrimSpace(input)
	upper := strings.ToUpper(trimmed)
	re := regexp.MustCompile(`[^A-Z0-9_]`)
	sanitized := re.ReplaceAllString(upper, "_")
	return strings.Trim(sanitized, "_")
}

// queryPersistentVolumeClaims lists the PVCs in all namespaces, with a short timeout. It's a var so
// tests can replace it.
var queryPersistentVolumeClaims = func(kubeConfigPath string) (*corev1.PersistentVolumeClaimList, error) {
	config, err := clientcmd.BuildConfigFromFlags("", kubeConfigPath)
	if err != nil {
		return nil, err
	}
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), constants.KubernetesShortTimeout)
	defer cancel()

	pvcs, err := clientset.CoreV1().PersistentVolumeClaims("").List(ctx, metav1.ListOptions{})
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, werror.Wrap(err, "timeout querying PVCs")
		}
		return nil, err
	}

	return pvcs, nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ EnvPrinter = (*KubeEnvPrinter)(nil)
