// The kubernetes_manager_blueprint file holds the blueprint operations of the BaseKubernetesManager.
// It provides apply, delete, and prune of a full blueprint and of the sources that it references.
// It orders a delete so that dependents go before their dependencies.
// It suspends each Kustomization before a delete and resumes it when its delete starts or the delete aborts.

package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	meta "github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime/config"
	runtimegit "github.com/windsorcli/cli/pkg/runtime/git"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// =============================================================================
// Public Methods
// =============================================================================

// ApplyBlueprint applies a blueprint in this order: the namespace, the repository and the remote sources,
// the blueprint ConfigMaps, then each Kustomization with its values ConfigMap. It skips disabled and
// destroy-only Kustomizations, the local template source, and any source with no URL. It then resumes each Kustomization that
// run-once mode suspended. Each Kustomization and, through CommonMetadata, each
// resource it manages gets the context ownership labels. It stops at the first step that fails.
func (k *BaseKubernetesManager) ApplyBlueprint(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
	if err := k.CreateNamespace(namespace); err != nil {
		return werror.Wrap(err, "failed to create namespace")
	}

	mode := k.gitopsMode()

	if blueprint.Repository.Url != "" {
		var secretName string
		if blueprint.Repository.SecretName != nil {
			secretName = *blueprint.Repository.SecretName
		}
		source := blueprintv1alpha1.Source{
			Name:       blueprint.Metadata.Name,
			Url:        blueprint.Repository.Url,
			Ref:        blueprint.Repository.Ref,
			SecretName: secretName,
		}
		if err := k.applyBlueprintSource(source, namespace, true); err != nil {
			return werror.Wrap(err, "failed to apply blueprint repository")
		}
	}

	for _, source := range blueprint.Sources {
		if blueprintv1alpha1.IsLocalTemplateSource(source) || source.Url == "" {
			continue
		}
		if err := k.applyBlueprintSource(source, namespace, false); err != nil {
			return werror.Wrap(err, "failed to apply source %s", source.Name)
		}
	}

	defaultSourceName := blueprint.Metadata.Name

	if blueprint.ConfigMaps != nil {
		for configMapName, data := range blueprint.ConfigMaps {
			if err := k.ApplyConfigMap(configMapName, namespace, data); err != nil {
				return werror.Wrap(err, "failed to create ConfigMap %s", configMapName)
			}
		}
	}

	for _, kustomization := range blueprint.Kustomizations {
		if !kustomization.IsInstallable() {
			continue
		}
		if len(kustomization.Substitutions) > 0 {
			configMapName := fmt.Sprintf("values-%s", kustomization.Name)
			if err := k.ApplyConfigMap(configMapName, namespace, kustomization.Substitutions); err != nil {
				return werror.Wrap(err, "failed to create ConfigMap for kustomization %s", kustomization.Name)
			}
		}
		fluxKustomization := FluxKustomization(&kustomization, k.basePrefix, namespace, defaultSourceName, blueprint.Sources, mode, blueprint.ConfigMaps)

		fluxKustomization.Labels = k.ownershipLabels()
		fluxKustomization.Spec.CommonMetadata = &kustomizev1.CommonMetadata{
			Labels: k.ownershipLabels(),
		}

		if err := k.ApplyKustomization(fluxKustomization); err != nil {
			return werror.Wrap(err, "failed to apply kustomization %s", kustomization.Name)
		}
	}

	return k.resumeSuspended(blueprint, namespace)
}

// DeleteBlueprint runs the destroy-only Kustomizations, then deletes the regular ones, dependents first.
// It deletes a disabled Kustomization too, because one can still run, but it does not run a disabled hook.
// Each delete waits under spec.deletionPolicy=WaitForTermination, so cloud resources release first.
// It first resumes each Kustomization that run-once mode suspended.
// It waits for the load balancers that an earlier destroy left behind, before it deletes a regular one.
// When a regular delete fails, it skips only the dependency closure of that Kustomization.
// A retry walks the full blueprint again, and a Kustomization that is already gone returns at once.
func (k *BaseKubernetesManager) DeleteBlueprint(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
	defaultSourceName := blueprint.Metadata.Name

	if err := k.resumeNamed(deletableNames(blueprint), namespace); err != nil {
		return werror.Wrap(err, "destroy aborted")
	}

	destroyOnly := []blueprintv1alpha1.Kustomization{}
	for _, kustomization := range blueprint.Kustomizations {
		if kustomization.IsDisabled() || kustomization.DestroyOnly == nil || !*kustomization.DestroyOnly {
			continue
		}
		destroy := kustomization.Destroy.ToBool()
		if destroy != nil && !*destroy {
			continue
		}
		destroyOnly = append(destroyOnly, kustomization)
	}
	if len(destroyOnly) > 0 {
		if errs := k.processDestroyOnlyKustomizations(ctx, destroyOnly, blueprint, namespace, defaultSourceName); len(errs) > 0 {
			return werror.Wrap(errors.Join(errs...), "destroy-only hooks failed")
		}
	}

	eligible := make([]blueprintv1alpha1.Kustomization, 0, len(blueprint.Kustomizations))
	for _, kustomization := range blueprint.Kustomizations {
		if kustomization.DestroyOnly != nil && *kustomization.DestroyOnly {
			continue
		}
		destroy := kustomization.Destroy.ToBool()
		if destroy != nil && !*destroy {
			continue
		}
		eligible = append(eligible, kustomization)
	}
	for _, kustomization := range eligible {
		if err := k.setKustomizationSuspend(kustomization.Name, namespace, true); err != nil {
			return k.abortDestroy(eligible, namespace, werror.Wrap(err, "destroy aborted: failed to suspend kustomization %q", kustomization.Name))
		}
	}

	if err := k.waitForPendingLoadBalancers(ctx); err != nil {
		return k.abortDestroy(eligible, namespace, werror.Wrap(err, "destroy aborted"))
	}

	if err := k.remediateLoadBalancerOwners(eligible, namespace); err != nil {
		return k.abortDestroy(eligible, namespace, werror.Wrap(err, "destroy aborted"))
	}

	blocked := map[string]bool{}
	var failures []error
	for _, kustomization := range orderForDestroy(ctx, eligible, "destroy") {
		if blocked[kustomization.Name] {
			continue
		}
		opCtx, end := presenter.Begin(ctx, "kustomize:"+kustomization.Name, fmt.Sprintf("Destroying kustomization %s", kustomization.Name))
		if err := k.setKustomizationSuspend(kustomization.Name, namespace, false); err != nil {
			failure := werror.Wrap(err, "failed to resume kustomization %q before delete", kustomization.Name)
			end(failure)
			failures = append(failures, failure)
			k.blockDependencyClosure(ctx, eligible, kustomization.Name, blocked)
			continue
		}
		k.waitForResumeReconcile(kustomization.Name, namespace)
		destroy := kustomization.Destroy.ToBool()
		expectWaitForTermination := destroy == nil || *destroy
		if err := k.deleteKustomizationAndLoadBalancers(opCtx, kustomization, namespace, &expectWaitForTermination); err != nil {
			failure := werror.Wrap(err, "failed to delete kustomization %q", kustomization.Name)
			end(failure)
			failures = append(failures, failure)
			k.blockDependencyClosure(ctx, eligible, kustomization.Name, blocked)
			continue
		}
		end(nil)
	}

	if len(failures) > 0 {
		return werror.Wrap(errors.Join(failures...), "%d kustomization(s) failed to delete. Each one's dependency closure was left alone, to avoid orphaning what it may still need", len(failures))
	}
	return nil
}

// PruneBlueprint deletes the Kustomizations of this context that the blueprint does not declare.
// It selects on the windsorcli.dev/context-id label, so it never touches another context's objects.
// It deletes dependents first, from the live spec.dependsOn, and joins the delete errors.
// The caller MUST pass the blueprint with its CRD layers, or prune deletes those layers.
func (k *BaseKubernetesManager) PruneBlueprint(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
	if blueprint == nil {
		return fmt.Errorf("blueprint not provided")
	}

	orphans, err := k.contextOrphanKustomizations(blueprint, namespace)
	if err != nil {
		return err
	}

	if len(orphans) == 0 {
		return nil
	}

	orphanNames := make([]string, 0, len(orphans))
	for _, orphan := range orphans {
		orphanNames = append(orphanNames, orphan.Name)
	}
	if err := k.resumeNamed(orphanNames, namespace); err != nil {
		return werror.Wrap(err, "prune aborted")
	}

	var errs []error
	for _, orphan := range orderForDestroy(ctx, orphans, "prune") {
		opCtx, end := presenter.Begin(ctx, "kustomize:"+orphan.Name, fmt.Sprintf("Pruning orphaned kustomization %s", orphan.Name))
		if err := k.DeleteKustomization(opCtx, orphan.Name, namespace); err != nil {
			failure := werror.Wrap(err, "failed to prune kustomization %q", orphan.Name)
			end(failure)
			errs = append(errs, failure)
			continue
		}
		end(nil)
	}
	return errors.Join(errs...)
}

// ListPrunableKustomizations returns the names of this context's Kustomizations that the blueprint no
// longer declares — exactly what PruneBlueprint would delete, in reverse-dependency order. It is the
// read-only input to plan's prune preview and upgrade's confirmation gate; it deletes nothing.
func (k *BaseKubernetesManager) ListPrunableKustomizations(blueprint *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
	if blueprint == nil {
		return nil, fmt.Errorf("blueprint not provided")
	}

	orphans, err := k.contextOrphanKustomizations(blueprint, namespace)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(orphans))
	for _, orphan := range orderForDestroy(context.Background(), orphans, "prune") {
		names = append(names, orphan.Name)
	}
	return names, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// blockDependencyClosure adds the dependency closure of failedName to blocked, so the walk skips it.
// A controller in that closure can still be necessary to finish the failed delete.
// It warns through the presenter in ctx about each skipped name other than failedName.
func (k *BaseKubernetesManager) blockDependencyClosure(ctx context.Context, eligible []blueprintv1alpha1.Kustomization, failedName string, blocked map[string]bool) {
	closure := dependencyClosure(eligible, failedName)
	skipped := make([]string, 0, len(closure))
	for name := range closure {
		blocked[name] = true
		if name != failedName {
			skipped = append(skipped, name)
		}
	}
	if len(skipped) == 0 {
		return
	}
	slices.Sort(skipped)
	word := "dependency"
	if len(skipped) != 1 {
		word = "dependencies"
	}
	presenter.Warn(ctx, fmt.Sprintf("kustomization %s failed to delete; skipping %d %s it may still need: %s", failedName, len(skipped), word, strings.Join(skipped, ", ")))
}

// abortDestroy un-suspends every eligible Kustomization before propagating cause, so a
// DeleteBlueprint failure never leaves objects suspended with nothing left to resume them.
// setKustomizationSuspend is a no-op against objects already unsuspended or gone. It stops early
// on a request timeout rather than repeating a call the unreachable cluster will fail again.
func (k *BaseKubernetesManager) abortDestroy(eligible []blueprintv1alpha1.Kustomization, namespace string, cause error) error {
	errs := []error{cause}
	for idx, kustomization := range eligible {
		err := k.setKustomizationSuspend(kustomization.Name, namespace, false)
		if err == nil {
			continue
		}
		errs = append(errs, werror.Wrap(err, "failed to un-suspend kustomization %q during abort cleanup", kustomization.Name))
		if errors.Is(err, context.DeadlineExceeded) {
			if remaining := len(eligible) - idx - 1; remaining > 0 {
				errs = append(errs, fmt.Errorf("stopping abort cleanup after a request timeout: %d more kustomization(s) left un-suspended, since the cluster is not answering", remaining))
			}
			break
		}
	}
	return errors.Join(errs...)
}

// contextOrphanKustomizations lists the live Kustomizations belonging to this context (by the
// windsorcli.dev/context-id label) that the blueprint no longer declares — the set Prune deletes and
// ListPrunableKustomizations reports. It scopes strictly to this context, so kustomizations owned by
// other contexts (or by no Windsor context) are never returned. Disabled and destroy-only entries are not desired.
// Each orphan carries its live spec.dependsOn for reverse-dependency ordering.
func (k *BaseKubernetesManager) contextOrphanKustomizations(blueprint *blueprintv1alpha1.Blueprint, namespace string) ([]blueprintv1alpha1.Kustomization, error) {
	contextID := k.configHandler.GetString("id")
	if contextID == "" {
		return nil, werror.New("The context has no id, so windsor cannot find the kustomizations that it owns.",
			"Run windsor init to set the context id.", nil)
	}

	desired := make(map[string]bool, len(blueprint.Kustomizations))
	for _, kustomization := range blueprint.Kustomizations {
		if !kustomization.IsInstallable() {
			continue
		}
		desired[kustomization.Name] = true
	}

	gvr := schema.GroupVersionResource{
		Group:    "kustomize.toolkit.fluxcd.io",
		Version:  "v1",
		Resource: "kustomizations",
	}
	list, err := k.client.ListResources(gvr, namespace)
	if err != nil {
		return nil, werror.Wrap(err, "failed to list kustomizations")
	}

	orphans := make([]blueprintv1alpha1.Kustomization, 0)
	for i := range list.Items {
		item := list.Items[i]
		if item.GetLabels()["windsorcli.dev/context-id"] != contextID {
			continue
		}
		name := item.GetName()
		if desired[name] {
			continue
		}
		orphans = append(orphans, blueprintv1alpha1.Kustomization{
			Name:      name,
			DependsOn: dependsOnFromObject(item),
		})
	}
	return orphans, nil
}

// processDestroyOnlyKustomizations applies all destroy-only kustomizations, waits for all to become ready, then deletes all.
// This approach ensures dependencies remain available while Flux reconciles dependent kustomizations.
// The wait follows a watch and fails at once on a list error or on a failure Reason of a named kustomization.
// Returns a slice of errors encountered during the process, which may be empty if no errors occurred.
func (k *BaseKubernetesManager) processDestroyOnlyKustomizations(ctx context.Context, kustomizations []blueprintv1alpha1.Kustomization, blueprint *blueprintv1alpha1.Blueprint, namespace, defaultSourceName string) []error {
	mode := k.gitopsMode()
	var errs []error

	destroyOnlyNames := make(map[string]bool)
	for _, kust := range kustomizations {
		destroyOnlyNames[kust.Name] = true
	}

	appliedKustomizations := []blueprintv1alpha1.Kustomization{}

	for _, kustomization := range kustomizations {
		if len(kustomization.Substitutions) > 0 {
			configMapName := fmt.Sprintf("values-%s", kustomization.Name)
			if err := k.ApplyConfigMap(configMapName, namespace, kustomization.Substitutions); err != nil {
				errs = append(errs, werror.Wrap(err, "failed to create ConfigMap for destroy-only kustomization %s", kustomization.Name))
				for i := len(appliedKustomizations) - 1; i >= 0; i-- {
					appliedKust := appliedKustomizations[i]
					if deleteErr := k.deleteKustomization(ctx, appliedKust.Name, namespace, nil, kustomizationDeleteTimeout(appliedKust), true); deleteErr != nil {
						errs = append(errs, werror.Wrap(deleteErr, "failed to delete failed destroy-only kustomization %s", appliedKust.Name))
					}
				}
				return errs
			}
		}

		fluxKustomization := FluxKustomization(&kustomization, k.basePrefix, namespace, defaultSourceName, blueprint.Sources, mode, blueprint.ConfigMaps)

		fluxKustomization.Labels = k.ownershipLabels()
		fluxKustomization.Spec.CommonMetadata = &kustomizev1.CommonMetadata{
			Labels: k.ownershipLabels(),
		}

		filteredDependsOn := make([]kustomizev1.DependencyReference, 0)
		for _, dep := range fluxKustomization.Spec.DependsOn {
			if destroyOnlyNames[dep.Name] {
				filteredDependsOn = append(filteredDependsOn, dep)
			}
		}
		fluxKustomization.Spec.DependsOn = filteredDependsOn

		_, end := presenter.Begin(ctx, "kustomize:"+kustomization.Name, fmt.Sprintf("Applying destroy-only kustomization %s", kustomization.Name))

		if err := k.ApplyKustomization(fluxKustomization); err != nil {
			failure := werror.Wrap(err, "failed to apply destroy-only kustomization %s", kustomization.Name)
			end(failure)
			errs = append(errs, failure)
			for i := len(appliedKustomizations) - 1; i >= 0; i-- {
				appliedKust := appliedKustomizations[i]
				if deleteErr := k.deleteKustomization(ctx, appliedKust.Name, namespace, nil, kustomizationDeleteTimeout(appliedKust), true); deleteErr != nil {
					errs = append(errs, werror.Wrap(deleteErr, "failed to delete failed destroy-only kustomization %s", appliedKust.Name))
				}
			}
			return errs
		}
		end(nil)
		appliedKustomizations = append(appliedKustomizations, kustomization)
	}

	kustomizationNames := make([]string, len(kustomizations))
	for i, kust := range kustomizations {
		kustomizationNames[i] = kust.Name
	}

	_, endWait := presenter.Begin(ctx, "kustomize:destroy-only-wait", fmt.Sprintf("Waiting for %d destroy-only kustomization(s) to become ready", len(kustomizations)))

	check := func(byName map[string]*unstructured.Unstructured) (bool, error) {
		allReady := true
		for _, name := range kustomizationNames {
			ready, pending, failed := kustomizationConditionStatus(byName[name])
			if failed != nil {
				return false, failed
			}
			if pending != nil {
				return false, pending
			}
			allReady = allReady && ready
		}
		return allReady, nil
	}
	onError := func(err error) error {
		return werror.Wrap(err, "failed to list kustomizations")
	}
	waitErr := k.watchKustomizations(ctx, k.Timing.KustomizationReconcileTimeout, check, onError)

	if waitErr != nil {
		endWait(fmt.Errorf("destroy-only kustomizations did not become ready"))
		if errors.Is(waitErr, errKustomizationWaitTimeout) {
			errs = append(errs, fmt.Errorf("destroy-only kustomizations did not become ready within timeout - cleanup may not have completed%s", k.describeNotReadyKustomizations(kustomizationNames, k.gitopsNamespace(), time.Now().Add(k.Timing.NotReadyDescribeBudget))))
		} else {
			errs = append(errs, werror.Wrap(waitErr, "destroy-only kustomizations failed"))
		}
		for i := len(kustomizations) - 1; i >= 0; i-- {
			kustomization := kustomizations[i]
			if deleteErr := k.deleteKustomization(ctx, kustomization.Name, namespace, nil, kustomizationDeleteTimeout(kustomization), true); deleteErr != nil {
				errs = append(errs, werror.Wrap(deleteErr, "failed to delete failed destroy-only kustomization %s", kustomization.Name))
			}
		}
		return errs
	}
	endWait(nil)

	for _, kustomization := range orderForDestroy(ctx, kustomizations, "destroy-only") {
		opCtx, end := presenter.Begin(ctx, "kustomize:"+kustomization.Name, fmt.Sprintf("Destroying destroy-only kustomization %s", kustomization.Name))

		if err := k.deleteKustomization(opCtx, kustomization.Name, namespace, nil, kustomizationDeleteTimeout(kustomization), true); err != nil {
			failure := werror.Wrap(err, "failed to delete destroy-only kustomization %s", kustomization.Name)
			end(failure)
			errs = append(errs, failure)
		} else {
			end(nil)
		}
	}

	return errs
}

// applyBlueprintSource applies a blueprint Source as a GitRepository or OCIRepository resource.
// It routes to the appropriate repository type based on the source URL and applies it to the
// cluster. isPrimary is true for the blueprint's own repository (the top-level "repository:"
// field) and selects the short, continuously-polled default interval rather than the long
// pinned-vendor-source default; see constants.FluxSourceInterval.
func (k *BaseKubernetesManager) applyBlueprintSource(source blueprintv1alpha1.Source, namespace string, isPrimary bool) error {
	if strings.HasPrefix(source.Url, "oci://") {
		return k.applyBlueprintOCIRepository(source, namespace, isPrimary)
	}
	return k.applyBlueprintGitRepository(source, namespace, isPrimary)
}

// setKustomizationSuspend patches spec.suspend on a Kustomization. DeleteBlueprint
// suspends every eligible Kustomization up front, since an un-deleted one that keeps
// reconciling can re-create a resource another component's Helm uninstall is mid-way
// through deleting, deadlocking it. It then resumes each one right before deleting it,
// since the finalizer only prunes inventory when not suspended — deleting while still
// suspended would orphan resources. A NotFound Kustomization is treated as success.
func (k *BaseKubernetesManager) setKustomizationSuspend(name, namespace string, suspend bool) error {
	gvr := schema.GroupVersionResource{
		Group:    "kustomize.toolkit.fluxcd.io",
		Version:  "v1",
		Resource: "kustomizations",
	}
	patch := fmt.Appendf(nil, `{"spec":{"suspend":%t}}`, suspend)
	opts := metav1.PatchOptions{FieldManager: "windsor-cli"}
	if _, err := k.client.PatchResource(context.Background(), gvr, namespace, name, types.MergePatchType, patch, opts); err != nil {
		if isNotFoundError(err) {
			return nil
		}
		return err
	}
	return nil
}

// waitForResumeReconcile waits up to kustomizationReconcileSleep until status.observedGeneration of a
// resumed Kustomization reaches metadata.generation. A delete during that reconcile can strand the object.
// The wait is best effort: it returns on a read error or at the deadline, and never sleeps past the deadline.
func (k *BaseKubernetesManager) waitForResumeReconcile(name, namespace string) {
	deadline := k.Shims.TimeNow().Add(k.Timing.KustomizationReconcileSleep)
	for {
		obj, err := k.client.GetResource(kustomizationsGVR, namespace, name)
		if err != nil {
			return
		}
		if reconcileGenerationSettled(obj) {
			return
		}
		remaining := deadline.Sub(k.Shims.TimeNow())
		if remaining <= 0 {
			return
		}
		k.Shims.TimeSleep(min(k.Timing.KustomizationWaitPollInterval, remaining))
	}
}

// applyBlueprintGitRepository converts and applies a blueprint Source as a GitRepository.
// isPrimary selects the short, continuously-polled interval default for the blueprint's own
// repository rather than the long pinned-vendor-source default; see constants.FluxSourceInterval.
func (k *BaseKubernetesManager) applyBlueprintGitRepository(source blueprintv1alpha1.Source, namespace string, isPrimary bool) error {
	sourceUrl := runtimegit.NormalizeRemoteURL(source.Url)

	gitRepo := &sourcev1.GitRepository{
		TypeMeta: metav1.TypeMeta{
			Kind:       "GitRepository",
			APIVersion: "source.toolkit.fluxcd.io/v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      source.Name,
			Namespace: namespace,
		},
		Spec: sourcev1.GitRepositorySpec{
			URL: sourceUrl,
			Interval: metav1.Duration{
				Duration: constants.FluxSourceInterval(isPrimary),
			},
			Timeout: &metav1.Duration{
				Duration: constants.DefaultFluxSourceTimeout,
			},
			Reference: &sourcev1.GitRepositoryRef{
				Branch: source.Ref.Branch,
				Tag:    source.Ref.Tag,
				SemVer: source.Ref.SemVer,
				Commit: source.Ref.Commit,
			},
		},
	}

	if source.SecretName != "" {
		gitRepo.Spec.SecretRef = &meta.LocalObjectReference{
			Name: source.SecretName,
		}
	}

	return k.ApplyGitRepository(gitRepo)
}

// applyBlueprintOCIRepository converts and applies a blueprint Source as an OCIRepository.
// isPrimary selects the short, continuously-polled interval default for the blueprint's own
// repository rather than the long pinned-vendor-source default; see constants.FluxSourceInterval.
// Checks for a "@sha256:<hex>" digest before the tag split, since the digest also has a colon.
// When source.Digest is set, spec.ref keeps the tag and adds the digest, and Flux pulls by the digest.
// When the context has a mirror for the source host, spec.url names the mirror, and an http mirror sets spec.insecure.
func (k *BaseKubernetesManager) applyBlueprintOCIRepository(source blueprintv1alpha1.Source, namespace string, isPrimary bool) error {
	ociURL := source.Url
	var ref *sourcev1.OCIRepositoryRef

	if atIdx := strings.Index(ociURL, "@sha256:"); atIdx > len("oci://") {
		ociURL = ociURL[:atIdx]
		ref = &sourcev1.OCIRepositoryRef{
			Digest: source.Url[atIdx+1:],
		}
	} else if lastColon := strings.LastIndex(ociURL, ":"); lastColon > len("oci://") {
		if tagPart := ociURL[lastColon+1:]; tagPart != "" && !strings.Contains(tagPart, "/") {
			ociURL = ociURL[:lastColon]
			ref = &sourcev1.OCIRepositoryRef{
				Tag: tagPart,
			}
		}
	}

	if ref == nil && (source.Ref.Tag != "" || source.Ref.SemVer != "" || source.Ref.Commit != "") {
		ref = &sourcev1.OCIRepositoryRef{
			Tag:    source.Ref.Tag,
			SemVer: source.Ref.SemVer,
			Digest: source.Ref.Commit,
		}
	}

	if ref == nil {
		ref = &sourcev1.OCIRepositoryRef{
			Tag: "latest",
		}
	}

	if source.Digest != "" && ref.Digest == "" && ref.SemVer == "" {
		ref.Digest = source.Digest
	}

	mirrors, err := config.NewMirrors(k.configHandler.GetHeader().Registries)
	if err != nil {
		return err
	}
	ociURL, insecure := mirrors.OCIURL(ociURL)

	ociRepo := &sourcev1.OCIRepository{
		TypeMeta: metav1.TypeMeta{
			Kind:       "OCIRepository",
			APIVersion: "source.toolkit.fluxcd.io/v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      source.Name,
			Namespace: namespace,
		},
		Spec: sourcev1.OCIRepositorySpec{
			URL: ociURL,
			Interval: &metav1.Duration{
				Duration: constants.FluxSourceInterval(isPrimary),
			},
			Timeout: &metav1.Duration{
				Duration: constants.DefaultFluxSourceTimeout,
			},
			Reference: ref,
			Insecure:  insecure,
		},
	}

	if source.SecretName != "" {
		ociRepo.Spec.SecretRef = &meta.LocalObjectReference{
			Name: source.SecretName,
		}
	}

	return k.ApplyOCIRepository(ociRepo)
}

// =============================================================================
// Helpers
// =============================================================================

// reconcileGenerationSettled reports whether a Kustomization's status.observedGeneration
// has caught up to metadata.generation. A match means the most recent spec change has
// been through a full reconcile.
func reconcileGenerationSettled(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	observed, found, err := unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	if err != nil || !found {
		return false
	}
	return observed >= obj.GetGeneration()
}

// dependsOnFromObject extracts the dependency names from a live Kustomization's spec.dependsOn,
// used to order pruned kustomizations so dependents are deleted before their dependencies.
func dependsOnFromObject(obj unstructured.Unstructured) []string {
	raw, found, err := unstructured.NestedSlice(obj.Object, "spec", "dependsOn")
	if err != nil || !found {
		return nil
	}
	deps := make([]string, 0, len(raw))
	for _, entry := range raw {
		entryMap, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if name, ok := entryMap["name"].(string); ok && name != "" {
			deps = append(deps, name)
		}
	}
	return deps
}

// orderForDestroy returns ks in reverse-topological order, so dependents come before their dependencies.
// On a dependency cycle, it warns through the presenter in ctx and returns ks in reverse order.
// Blueprint validation rejects cycles, so this fallback only lets a malformed blueprint tear down.
// The label, such as "destroy" or "destroy-only", identifies the caller in the warning.
func orderForDestroy(ctx context.Context, ks []blueprintv1alpha1.Kustomization, label string) []blueprintv1alpha1.Kustomization {
	ordered, err := reverseTopologicalKustomizations(ks)
	if err != nil {
		presenter.Warn(ctx, fmt.Sprintf("could not compute reverse-topological %s order (%v); falling back to reverse-array order", label, err))
		ordered = make([]blueprintv1alpha1.Kustomization, len(ks))
		for i, kustomization := range ks {
			ordered[len(ks)-1-i] = kustomization
		}
	}
	return ordered
}

// reverseTopologicalKustomizations returns ks with each Kustomization before its DependsOn entries.
// Independent entries keep reverse input order, and a DependsOn name not in ks adds no edge.
// It returns an error on a cycle of two or more entries. It does not check a one-entry slice,
// so a self-loop on a single Kustomization is not detected.
func reverseTopologicalKustomizations(ks []blueprintv1alpha1.Kustomization) ([]blueprintv1alpha1.Kustomization, error) {
	if len(ks) == 0 {
		return []blueprintv1alpha1.Kustomization{}, nil
	}
	if len(ks) == 1 {
		out := make([]blueprintv1alpha1.Kustomization, 1)
		out[0] = ks[0]
		return out, nil
	}

	nameToIndex := make(map[string]int, len(ks))
	for i := range ks {
		nameToIndex[ks[i].Name] = i
	}

	forward := make([]int, 0, len(ks))
	visited := make(map[int]bool, len(ks))
	visiting := make(map[int]bool, len(ks))

	var visit func(idx int) error
	visit = func(idx int) error {
		if visiting[idx] {
			return fmt.Errorf("dependency cycle detected involving kustomization %q", ks[idx].Name)
		}
		if visited[idx] {
			return nil
		}
		visiting[idx] = true
		for _, dep := range ks[idx].DependsOn {
			depIdx, ok := nameToIndex[dep]
			if !ok {
				continue
			}
			if err := visit(depIdx); err != nil {
				return err
			}
		}
		visiting[idx] = false
		visited[idx] = true
		forward = append(forward, idx)
		return nil
	}

	for i := range ks {
		if !visited[i] {
			if err := visit(i); err != nil {
				return nil, err
			}
		}
	}

	out := make([]blueprintv1alpha1.Kustomization, len(ks))
	for i, idx := range forward {
		out[len(forward)-1-i] = ks[idx]
	}
	return out, nil
}

// dependencyClosure returns start and every name its DependsOn edges reach, transitively. In
// reverse-topological order these are exactly what is still pending when start stalls, and one of
// them may still be needed to resolve it. A DependsOn name missing from ks is treated as no-edge,
// matching reverseTopologicalKustomizations.
func dependencyClosure(ks []blueprintv1alpha1.Kustomization, start string) map[string]bool {
	byName := make(map[string]blueprintv1alpha1.Kustomization, len(ks))
	for _, k := range ks {
		byName[k.Name] = k
	}

	closure := map[string]bool{}
	var visit func(name string)
	visit = func(name string) {
		if closure[name] {
			return
		}
		closure[name] = true
		for _, dep := range byName[name].DependsOn {
			if _, ok := byName[dep]; ok {
				visit(dep)
			}
		}
	}
	visit(start)
	return closure
}
