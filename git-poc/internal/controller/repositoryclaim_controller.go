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

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	gitv1alpha1 "github.com/kalfda/git-poc/api/v1alpha1"
)

const claimFinalizer = "git.kalfda.org/repositoryclaim"

// RepositoryClaimReconciler reconciles a RepositoryClaim object: it creates
// (and owns) a Repository in the operator namespace, and once that is
// provisioned it reports the clone URLs (and credentials, if requested) in
// the claim's status.
type RepositoryClaimReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Namespace is the operator namespace, where Repositories live.
	Namespace string
}

// +kubebuilder:rbac:groups=git.kalfda.org,resources=repositoryclaims,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=git.kalfda.org,resources=repositoryclaims/finalizers,verbs=update
// +kubebuilder:rbac:groups=git.kalfda.org,resources=repositoryclaims/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=git.kalfda.org,resources=repositories,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=git.kalfda.org,resources=repositories/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=git.kalfda.org,resources=gitservers,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete

// repositoryName returns the name of the operator-internal Repository
// backing the given claim. It embeds the claim's namespace to make the name
// unique across namespaces.
func repositoryName(claim *gitv1alpha1.RepositoryClaim) string {
	return fmt.Sprintf("%s-%s", claim.Namespace, claim.Name)
}

// claimCredentialsSecretName returns the name of the Secret (in the claim's
// namespace) carrying the clone credentials.
func claimCredentialsSecretName(claim *gitv1alpha1.RepositoryClaim) string {
	if claim.Spec.CredentialsSecret != "" {
		return claim.Spec.CredentialsSecret
	}
	return claim.Name + "-git-credentials"
}

func (r *RepositoryClaimReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)

	var claim gitv1alpha1.RepositoryClaim
	if err := r.Get(ctx, req.NamespacedName, &claim); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Deletion: drop the backing Repository (which cascades to the git
	// server) and the credentials secret in the claim namespace.
	if !claim.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&claim, claimFinalizer) {
			var repo gitv1alpha1.Repository
			if err := r.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: repositoryName(&claim)}, &repo); err == nil {
				if err := r.Delete(ctx, &repo); err != nil {
					return ctrl.Result{}, err
				}
			} else if !apierrors.IsNotFound(err) {
				return ctrl.Result{}, err
			}
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Namespace: claim.Namespace, Name: claimCredentialsSecretName(&claim)}}
			_ = r.Delete(ctx, secret)
			controllerutil.RemoveFinalizer(&claim, claimFinalizer)
			if err := r.Update(ctx, &claim); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(&claim, claimFinalizer) {
		controllerutil.AddFinalizer(&claim, claimFinalizer)
		if err := r.Update(ctx, &claim); err != nil {
			return ctrl.Result{}, err
		}
	}

	// Which git server should serve this claim?
	server, err := pickGitServer(ctx, r.Client, claim.Spec.GitServerRef)
	if err != nil {
		return r.fail(ctx, &claim, "NoGitServer", err)
	}

	// Desired organization and repository name.
	org := claim.Spec.Organization
	if org == "" {
		org = server.Spec.DefaultOrganization
	}
	if org == "" {
		org = claim.Namespace
	}
	repoName := claim.Spec.RepositoryName
	if repoName == "" {
		repoName = claim.Name
	}

	// Create or update the operator-internal Repository. Only write when
	// the desired spec actually differs - we watch Repositories, so
	// unconditional updates would cause a reconcile loop.
	var repo gitv1alpha1.Repository
	err = r.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: repositoryName(&claim)}, &repo)
	if apierrors.IsNotFound(err) {
		repo = gitv1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{
			Name: repositoryName(&claim), Namespace: r.Namespace}}
		if err := r.Create(ctx, &repo); err != nil {
			return r.fail(ctx, &claim, "RepositoryCreateFailed", err)
		}
	} else if err != nil {
		return r.fail(ctx, &claim, "RepositoryLookupFailed", err)
	}
	desiredSpec := gitv1alpha1.RepositorySpec{
		ServerRef:           server.Name,
		Owner:               org,
		Name:                repoName,
		Description:         claim.Spec.Description,
		Public:              claim.Spec.Public,
		SSHPublicKey:        claim.Spec.SSHPublicKey,
		GenerateCredentials: claim.Spec.CredentialsSecret != "",
		ClaimRef: &corev1.ObjectReference{
			Kind:       "RepositoryClaim",
			APIVersion: gitv1alpha1.GroupVersion.String(),
			Namespace:  claim.Namespace,
			Name:       claim.Name,
			UID:        claim.UID,
		},
	}
	if !equality.Semantic.DeepEqual(repo.Spec, desiredSpec) {
		repo.Spec = desiredSpec
		if err := r.Update(ctx, &repo); err != nil {
			return r.fail(ctx, &claim, "RepositoryUpdateFailed", err)
		}
	}
	log.Info("ensured backing Repository", "repository", client.ObjectKeyFromObject(&repo))

	claim.Status.RepositoryRef = &corev1.ObjectReference{
		Kind:       "Repository",
		APIVersion: gitv1alpha1.GroupVersion.String(),
		Namespace:  repo.Namespace,
		Name:       repo.Name,
		UID:        repo.UID,
	}

	oldStatus := claim.Status

	// Wait until the Repository is provisioned.
	if repo.Status.Phase != "Ready" {
		claim.Status.Phase = "Pending"
		claim.Status.CloneURLHTTP = ""
		claim.Status.CloneURLSSH = ""
		claim.Status.CredentialsSecretRef = nil
		meta.SetStatusCondition(&claim.Status.Conditions, metav1.Condition{
			Type:    "Ready",
			Status:  metav1.ConditionFalse,
			Reason:  "Provisioning",
			Message: "waiting for repository to be provisioned",
		})
		if !equality.Semantic.DeepEqual(oldStatus, claim.Status) {
			return ctrl.Result{}, r.Status().Update(ctx, &claim)
		}
		return ctrl.Result{}, nil
	}

	// Copy the clone URLs into the claim status.
	claim.Status.CloneURLHTTP = repo.Status.CloneURLHTTP
	claim.Status.CloneURLSSH = repo.Status.CloneURLSSH

	// Copy the generated credentials into the claim's namespace, if any.
	if repo.Status.CredentialsSecretRef != nil {
		var src corev1.Secret
		if err := r.Get(ctx, types.NamespacedName{
			Namespace: r.Namespace, Name: repo.Status.CredentialsSecretRef.Name}, &src); err != nil {
			return r.fail(ctx, &claim, "CredentialsUnavailable", err)
		}
		dst := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Namespace: claim.Namespace, Name: claimCredentialsSecretName(&claim)}}
		_, err = controllerutil.CreateOrUpdate(ctx, r.Client, dst, func() error {
			dst.Data = src.Data
			dst.Type = corev1.SecretTypeOpaque
			return controllerutil.SetControllerReference(&claim, dst, r.Scheme)
		})
		if err != nil {
			return r.fail(ctx, &claim, "CredentialsSecretCreateFailed", err)
		}
		claim.Status.CredentialsSecretRef = &corev1.LocalObjectReference{Name: dst.Name}
	} else {
		claim.Status.CredentialsSecretRef = nil
	}

	claim.Status.Phase = "Ready"
	meta.SetStatusCondition(&claim.Status.Conditions, metav1.Condition{
		Type:    "Ready",
		Status:  metav1.ConditionTrue,
		Reason:  "Provisioned",
		Message: "repository ready",
	})
	if !equality.Semantic.DeepEqual(oldStatus, claim.Status) {
		return ctrl.Result{}, r.Status().Update(ctx, &claim)
	}
	return ctrl.Result{}, nil
}

func (r *RepositoryClaimReconciler) fail(ctx context.Context, claim *gitv1alpha1.RepositoryClaim, reason string, err error) (ctrl.Result, error) {
	oldStatus := claim.Status
	claim.Status.Phase = "Failed"
	meta.SetStatusCondition(&claim.Status.Conditions, metav1.Condition{
		Type:    "Ready",
		Status:  metav1.ConditionFalse,
		Reason:  reason,
		Message: err.Error(),
	})
	if equality.Semantic.DeepEqual(oldStatus, claim.Status) {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, r.Status().Update(ctx, claim)
}

// repositoryToClaim maps Repository events to the RepositoryClaim that owns
// them (via spec.claimRef), so claims get updated once provisioning
// finishes.
func (r *RepositoryClaimReconciler) repositoryToClaim(_ context.Context, obj client.Object) []reconcile.Request {
	repo, ok := obj.(*gitv1alpha1.Repository)
	if !ok || repo.Spec.ClaimRef == nil {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{
		Namespace: repo.Spec.ClaimRef.Namespace,
		Name:      repo.Spec.ClaimRef.Name,
	}}}
}

// SetupWithManager sets up the controller with the Manager.
func (r *RepositoryClaimReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&gitv1alpha1.RepositoryClaim{}).
		Watches(&gitv1alpha1.Repository{}, handler.EnqueueRequestsFromMapFunc(r.repositoryToClaim)).
		Named("repositoryclaim").
		Complete(r)
}
