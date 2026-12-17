/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"time"

	gitpocv1 "github.com/kalfda/git-poc/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	buildv1alpha1 "github.com/kalfda/build-operator/api/v1alpha1"
	"github.com/kalfda/build-operator/internal/decision"
	"github.com/kalfda/build-operator/internal/gitea"
	"github.com/kalfda/build-operator/internal/kalfyaml"
)

// BuildSourceReconciler reconciles a BuildSource object: observes the
// repository's kalf.yaml, validates the runtime/extension composition,
// and applies the rebuild rule (rebuild iff no attempt exists for the
// exact pair (source revision, resolved input set)).
type BuildSourceReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// APIReader reads objects straight from the API server (no
	// informer cache): used for Secrets, so the cached client never
	// starts a cluster-wide Secret informer (which would LIST every
	// secret in the cluster - OOM-bait on clusters with large
	// namespaces of ballast secrets)
	APIReader client.Reader
}

// +kubebuilder:rbac:groups=build.kalfda.org,resources=buildsources,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=build.kalfda.org,resources=buildsources/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=build.kalfda.org,resources=builds,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=build.kalfda.org,resources=builds/finalizers,verbs=update
// +kubebuilder:rbac:groups=build.kalfda.org,resources=buildsources/finalizers,verbs=update
// +kubebuilder:rbac:groups=build.kalfda.org,resources=builds/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=build.kalfda.org,resources=runtimes;extensions,verbs=get;list;watch
// +kubebuilder:rbac:groups=git.kalfda.org,resources=repositoryclaims,verbs=get;list;watch
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch

func (r *BuildSourceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var bs buildv1alpha1.BuildSource
	if err := r.Get(ctx, req.NamespacedName, &bs); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// --- 1. resolve the repository ----------------------------------
	cloneURL, username, password, requeue, err := r.resolveRepository(ctx, &bs)
	if err != nil || requeue {
		if err != nil {
			log.Error(err, "repository resolution failed")
			r.setCondition(ctx, &bs, "RepositoryReady", metav1.ConditionFalse, "RepositoryPending", err.Error())
		}
		if requeue {
			r.setCondition(ctx, &bs, "RepositoryReady", metav1.ConditionFalse, "RepositoryPending", "repository not provisioned yet")
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		return ctrl.Result{}, nil
	}

	base, owner, repo, err := gitea.ParseCloneURL(cloneURL)
	if err != nil {
		r.setCondition(ctx, &bs, "RepositoryReady", metav1.ConditionFalse, "InvalidRepository", err.Error())
		return ctrl.Result{}, nil
	}
	gc := &gitea.Client{BaseURL: base, Username: username, Password: password}

	branch := bs.Spec.Repository.Branch
	if branch == "" {
		if branch, err = gc.DefaultBranch(owner, repo); err != nil {
			r.setCondition(ctx, &bs, "RepositoryReady", metav1.ConditionFalse, "RepositoryUnreadable", err.Error())
			return ctrl.Result{RequeueAfter: 60 * time.Second}, nil
		}
	}
	sha, err := gc.BranchSHA(owner, repo, branch)
	if err != nil {
		r.setCondition(ctx, &bs, "RepositoryReady", metav1.ConditionFalse, "RepositoryUnreadable", err.Error())
		return ctrl.Result{RequeueAfter: 60 * time.Second}, nil
	}
	kalfBytes, err := gc.RawFile(owner, repo, branch, "kalf.yaml")
	if err != nil {
		// a pushed repo without kalf.yaml yet: visible, retried on next push/reconcile
		r.setCondition(ctx, &bs, "RepositoryReady", metav1.ConditionFalse, "NoKalfYaml", err.Error())
		return ctrl.Result{RequeueAfter: 60 * time.Second}, nil
	}
	kalf, err := kalfyaml.Parse(string(kalfBytes))
	if err != nil {
		r.setCondition(ctx, &bs, "ConfigurationInvalid", metav1.ConditionTrue, "KalfYamlInvalid", err.Error())
		return ctrl.Result{}, nil
	}
	r.setCondition(ctx, &bs, "RepositoryReady", metav1.ConditionTrue, "Ready", "")

	// --- 2. resolve runtime + extensions ----------------------------
	runtimeCR, err := r.resolveRuntime(ctx, kalf.Runtime)
	if err != nil {
		r.setCondition(ctx, &bs, "ConfigurationInvalid", metav1.ConditionTrue, "RuntimeNotFound", err.Error())
		return ctrl.Result{}, nil
	}
	extensions := map[string]*buildv1alpha1.Extension{}
	for _, name := range kalf.Extensions {
		ext, err := r.resolveExtension(ctx, name)
		if err != nil {
			r.setCondition(ctx, &bs, "ConfigurationInvalid", metav1.ConditionTrue, "ExtensionNotFound", err.Error())
			return ctrl.Result{}, nil
		}
		extensions[name] = ext
	}
	if err := decision.Validate(kalf, runtimeCR, extensions); err != nil {
		r.setCondition(ctx, &bs, "ConfigurationInvalid", metav1.ConditionTrue, "Incompatible", err.Error())
		return ctrl.Result{}, nil
	}
	r.setCondition(ctx, &bs, "ConfigurationInvalid", metav1.ConditionFalse, "Valid", "")

	// --- 3. the rebuild rule ----------------------------------------
	inputSet, err := decision.InputsFor(runtimeCR, extensionList(kalf.Extensions, extensions), kalf.Extensions)
	if err != nil {
		r.setCondition(ctx, &bs, "ConfigurationInvalid", metav1.ConditionTrue, "InputResolution", err.Error())
		return ctrl.Result{}, nil
	}

	var attempts buildv1alpha1.BuildList
	if err := r.List(ctx, &attempts, client.InNamespace(bs.Namespace),
		client.MatchingLabels{buildv1alpha1.LabelSource: bs.Name}); err != nil {
		return ctrl.Result{}, err
	}
	verdict := decision.Decide(bs.Name, sha, inputSet, attempts.Items)

	if verdict.CreateBuild {
		build := &buildv1alpha1.Build{
			ObjectMeta: metav1.ObjectMeta{
				Name:      verdict.BuildName,
				Namespace: bs.Namespace,
				Labels: map[string]string{
					buildv1alpha1.LabelSource:    bs.Name,
					buildv1alpha1.LabelRevision:  sha,
					buildv1alpha1.LabelInputSet:  verdict.InputSetHash,
				},
			},
			Spec: buildv1alpha1.BuildSpec{
				SourceRef: bs.Name,
				Source:    &buildv1alpha1.BuildSourceRef{Ref: branch},
			},
		}
		// the status subresource is not populated by Create (the
		// response decode also empties the in-memory status): keep the
		// provenance aside, then write it after, retrying on conflict
		// (the Build reconciler may touch status too)
		buildStatus := buildv1alpha1.BuildStatus{
			State:          buildv1alpha1.BuildPending,
			SourceRevision: buildv1alpha1.SourceRevision{Branch: branch, SHA: sha},
			Kalf:           observedKalf(kalf),
			Inputs:         verdict.InputSet,
			InputSet:       verdict.InputSetHash,
		}
		build.Status = buildStatus
		if err := ctrl.SetControllerReference(&bs, build, r.Scheme); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Create(ctx, build); err != nil {
			return ctrl.Result{}, err
		}
		if err := retryStatusUpdate(ctx, r, build.Namespace, build.Name, buildStatus); err != nil {
			return ctrl.Result{}, err
		}
		log.Info("created Build", "build", build.Name, "revision", sha, "inputSet", verdict.InputSetHash)
	}

	// --- 4. conditions + status --------------------------------------
	r.setCondition(ctx, &bs, "BuildFailing", boolCondition(verdict.Failing), "RebuildFailed",
		"the rebuild against the current inputs was attempted and failed")
	r.setCondition(ctx, &bs, "BuildOutdated", boolCondition(verdict.Outdated), "InputsStale",
		"the running build has stale revision or inputs")

	bs.Status.SourceRevision = buildv1alpha1.SourceRevision{Branch: branch, SHA: sha}
	bs.Status.Kalf = observedKalf(kalf)
	bs.Status.CloneURL = cloneURL
	if err := r.Status().Update(ctx, &bs); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// resolveRepository returns the clone URL and credentials for the
// BuildSource's repository: via its RepositoryClaim (the git plane
// copies repository-scoped credentials into the user's namespace), or
// via the spec's URL + authSecretRef.
func (r *BuildSourceReconciler) resolveRepository(ctx context.Context, bs *buildv1alpha1.BuildSource) (string, string, string, bool, error) {
	return resolveRepository(ctx, r.Client, r.APIReader, bs)
}

// resolveRepository returns the clone URL and credentials for a
// BuildSource's repository (shared by the BuildSource and Build
// controllers): via its RepositoryClaim (the git plane copies
// repository-scoped credentials into the user's namespace), or via the
// spec's URL + authSecretRef.
func resolveRepository(ctx context.Context, c client.Client, secrets client.Reader, bs *buildv1alpha1.BuildSource) (cloneURL, username, password string, requeue bool, err error) {
	spec := bs.Spec.Repository
	switch {
	case spec.RepositoryClaimRef != nil && spec.RepositoryClaimRef.Name != "":
		var claim gitpocv1.RepositoryClaim
		if err := c.Get(ctx, types.NamespacedName{Namespace: bs.Namespace, Name: spec.RepositoryClaimRef.Name}, &claim); err != nil {
			return "", "", "", true, fmt.Errorf("repository claim not found: %w", err)
		}
		if claim.Status.CloneURLHTTP == "" {
			return "", "", "", true, nil // still provisioning
		}
		cloneURL = claim.Status.CloneURLHTTP
		if ref := claim.Status.CredentialsSecretRef; ref != nil {
			var secret corev1.Secret
			if err := secrets.Get(ctx, types.NamespacedName{Namespace: bs.Namespace, Name: ref.Name}, &secret); err == nil {
				username, password = string(secret.Data["username"]), string(secret.Data["password"])
			}
		}
	case spec.URL != "":
		cloneURL = spec.URL
		if spec.AuthSecretRef != nil && spec.AuthSecretRef.Name != "" {
			var secret corev1.Secret
			if err := secrets.Get(ctx, types.NamespacedName{Namespace: bs.Namespace, Name: spec.AuthSecretRef.Name}, &secret); err == nil {
				username, password = string(secret.Data["username"]), string(secret.Data["password"])
			}
		}
	default:
		return "", "", "", false, fmt.Errorf("no repository: set repository.repositoryClaimRef or repository.url")
	}
	return cloneURL, username, password, false, nil
}

// resolveRuntime resolves a kalf.yaml runtime reference to its CR:
// the bare family name resolves to the family's default stream.
func (r *BuildSourceReconciler) resolveRuntime(ctx context.Context, name string) (*buildv1alpha1.Runtime, error) {
	var list buildv1alpha1.RuntimeList
	if err := r.List(ctx, &list, client.MatchingLabels{"kalfda.org/runtime-name": name}); err != nil {
		return nil, err
	}
	return pickDefaultRuntime(list.Items)
}

func pickDefaultRuntime(items []buildv1alpha1.Runtime) (*buildv1alpha1.Runtime, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("runtime family not found")
	}
	for i := range items {
		if items[i].Spec.Default {
			return &items[i], nil
		}
	}
	return nil, fmt.Errorf("runtime family has no default stream")
}

func (r *BuildSourceReconciler) resolveExtension(ctx context.Context, name string) (*buildv1alpha1.Extension, error) {
	var list buildv1alpha1.ExtensionList
	if err := r.List(ctx, &list, client.MatchingLabels{"kalfda.org/extension-name": name}); err != nil {
		return nil, err
	}
	if len(list.Items) == 0 {
		return nil, fmt.Errorf("extension %q not found", name)
	}
	for i := range list.Items {
		if list.Items[i].Spec.Default {
			return &list.Items[i], nil
		}
	}
	return nil, fmt.Errorf("extension %q has no default stream", name)
}

func (r *BuildSourceReconciler) setCondition(ctx context.Context, bs *buildv1alpha1.BuildSource, condType string, status metav1.ConditionStatus, reason, message string) {
	// set + persist immediately: early-return paths (repository pending,
	// configuration invalid, ...) must surface their conditions too
	if !meta.SetStatusCondition(&bs.Status.Conditions, metav1.Condition{
		Type: condType, Status: status, Reason: reason, Message: message,
		ObservedGeneration: bs.Generation,
	}) {
		return
	}
	if err := r.Status().Update(ctx, bs); err != nil {
		logf.FromContext(ctx).Error(err, "status update failed", "condition", condType)
	}
}

// retryStatusUpdate re-Gets and applies the given status, retrying on
// conflict (the Build reconciler may touch status too) and on NotFound
// (the informer cache may not have observed our own Create yet).
func retryStatusUpdate(ctx context.Context, r *BuildSourceReconciler, namespace, name string, status buildv1alpha1.BuildStatus) error {
	for i := 0; i < 5; i++ {
		var fresh buildv1alpha1.Build
		if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &fresh); err != nil {
			if apierrors.IsNotFound(err) {
				time.Sleep(200 * time.Millisecond)
				continue
			}
			return err
		}
		fresh.Status = status
		if err := r.Status().Update(ctx, &fresh); err == nil {
			return nil
		} else if !apierrors.IsConflict(err) {
			return err
		}
	}
	return fmt.Errorf("status update for %s: too many conflicts", name)
}

func boolCondition(b bool) metav1.ConditionStatus {
	if b {
		return metav1.ConditionTrue
	}
	return metav1.ConditionFalse
}

func extensionList(names []string, byName map[string]*buildv1alpha1.Extension) []*buildv1alpha1.Extension {
	var out []*buildv1alpha1.Extension
	for _, n := range names {
		if ext, ok := byName[n]; ok {
			out = append(out, ext)
		}
	}
	return out
}

func observedKalf(k *kalfyaml.KalfYaml) buildv1alpha1.ObservedKalf {
	return buildv1alpha1.ObservedKalf{
		APIVersion: k.APIVersion,
		Runtime:    k.Runtime,
		Extensions: k.Extensions,
		Interface:  k.Interface,
		EventTypes: k.EventTypes,
	}
}

// SetupWithManager watches BuildSources (primary), their Builds (for
// condition updates), and every Runtime/Extension CR - an input change
// fans out to all BuildSources (prototype-scale fan-out: re-reconcile
// everything; wave pacing is a fleet-scale concern).
func (r *BuildSourceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	allBuildSources := handler.EnqueueRequestsFromMapFunc(
		func(ctx context.Context, _ client.Object) []reconcile.Request {
			var list buildv1alpha1.BuildSourceList
			if err := r.List(ctx, &list); err != nil {
				return nil
			}
			reqs := make([]reconcile.Request, 0, len(list.Items))
			for _, bs := range list.Items {
				reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{
					Namespace: bs.Namespace, Name: bs.Name}})
			}
			return reqs
		})

	return ctrl.NewControllerManagedBy(mgr).
		For(&buildv1alpha1.BuildSource{}).
		Owns(&buildv1alpha1.Build{}).
		Watches(&buildv1alpha1.Runtime{}, allBuildSources).
		Watches(&buildv1alpha1.Extension{}, allBuildSources).
		Complete(r)
}

var _ = labels.Everything // keep labels import if unused later
