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

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	gitv1alpha1 "github.com/kalfda/git-poc/api/v1alpha1"
	"github.com/kalfda/git-poc/internal/gitea"
)

const repositoryFinalizer = "git.kalfda.org/repository"

// RepositoryReconciler reconciles a Repository object: it provisions the
// corresponding repository on the referenced GitServer and reflects its
// state in the status. Repositories are operator-internal resources.
type RepositoryReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Namespace is the operator namespace (where Repositories, admin
	// secrets and generated credential secrets live).
	Namespace string
}

// +kubebuilder:rbac:groups=git.kalfda.org,resources=repositories,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=git.kalfda.org,resources=repositories/finalizers,verbs=update
// +kubebuilder:rbac:groups=git.kalfda.org,resources=repositories/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=git.kalfda.org,resources=gitservers,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete

func (r *RepositoryReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx).WithValues("repository", req.NamespacedName)

	var repo gitv1alpha1.Repository
	if err := r.Get(ctx, req.NamespacedName, &repo); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Deletion: remove the repository (and its credentials) from the git
	// server before dropping our finalizer.
	if !repo.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&repo, repositoryFinalizer) {
			c, err := r.newClientForRepo(ctx, &repo)
			if err == nil {
				if err := c.DeleteRepository(ctx, repo.Spec.Owner, repo.Spec.Name); err != nil && !gitea.IsNotFound(err) {
					log.Error(err, "deleting repository from git server")
				}
				if err := c.DeleteToken(ctx, c.AdminUser(), repo.Name); err != nil {
					log.V(1).Info("deleting generated token (may not exist)", "error", err)
				}
			} else {
				log.Error(err, "cannot reach git server for cleanup; giving up on server-side deletion")
			}
			controllerutil.RemoveFinalizer(&repo, repositoryFinalizer)
			if err := r.Update(ctx, &repo); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(&repo, repositoryFinalizer) {
		controllerutil.AddFinalizer(&repo, repositoryFinalizer)
		if err := r.Update(ctx, &repo); err != nil {
			return ctrl.Result{}, err
		}
	}

	oldStatus := repo.Status
	repo.Status.Phase = "Pending"

	// Resolve the git server + credentials.
	var server gitv1alpha1.GitServer
	if err := r.Get(ctx, types.NamespacedName{Name: repo.Spec.ServerRef}, &server); err != nil {
		return r.fail(ctx, &repo, "GitServerUnavailable", err)
	}
	c, err := NewGiteaClient(ctx, r.Client, r.Namespace, &server)
	if err != nil {
		return r.fail(ctx, &repo, "CredentialsUnavailable", err)
	}

	// Ensure the owning organization exists.
	if err := c.EnsureOrganization(ctx, repo.Spec.Owner); err != nil {
		return r.fail(ctx, &repo, "OrganizationCreateFailed", err)
	}

	// Get or create the repository.
	grepo, err := c.GetRepository(ctx, repo.Spec.Owner, repo.Spec.Name)
	if err != nil {
		return r.fail(ctx, &repo, "RepositoryLookupFailed", err)
	}
	if grepo == nil {
		grepo, err = c.CreateOrganizationRepository(ctx, repo.Spec.Owner, gitea.Repository{
			Name:        repo.Spec.Name,
			Description: repo.Spec.Description,
			Private:     !repo.Spec.Public,
		})
		if err != nil {
			return r.fail(ctx, &repo, "RepositoryCreateFailed", err)
		}
		log.Info("created repository on git server", "owner", repo.Spec.Owner, "repo", repo.Spec.Name, "id", grepo.ID)
	}

	// Register the SSH deploy key, if requested.
	if repo.Spec.SSHPublicKey != "" {
		if err := c.AddDeployKey(ctx, repo.Spec.Owner, repo.Spec.Name, "git-poc-"+repo.Name, repo.Spec.SSHPublicKey); err != nil {
			return r.fail(ctx, &repo, "DeployKeyFailed", err)
		}
	}

	// Generate repository-scoped credentials, if requested. Skip if we
	// already have a credentials secret (so tokens are not invalidated on
	// every reconcile).
	if repo.Spec.GenerateCredentials {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      credentialsSecretName(&repo),
				Namespace: r.Namespace,
			},
		}
		if err := r.Get(ctx, client.ObjectKeyFromObject(secret), secret); err != nil {
			// Remove a stale token from a previous failed attempt (name
			// collisions would make token creation fail).
			_ = c.DeleteToken(ctx, c.AdminUser(), repo.Name)
			token, err := c.CreateRepositoryToken(ctx, c.AdminUser(), repo.Name, grepo.ID)
			if err != nil {
				return r.fail(ctx, &repo, "TokenCreateFailed", err)
			}
			if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
				secret.Data = map[string][]byte{
					"username": []byte(c.AdminUser()),
					"password": []byte(token),
				}
				return controllerutil.SetControllerReference(&repo, secret, r.Scheme)
			}); err != nil {
				return r.fail(ctx, &repo, "CredentialsSecretFailed", err)
			}
			log.Info("generated repository credentials")
		}
		repo.Status.CredentialsSecretRef = &corev1.LocalObjectReference{Name: secret.Name}
	} else {
		repo.Status.CredentialsSecretRef = nil
		// Clean up a possibly stale credentials secret.
		var stale corev1.Secret
		if err := r.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: credentialsSecretName(&repo)}, &stale); err == nil {
			_ = r.Delete(ctx, &stale)
		}
	}

	repo.Status.RepositoryID = grepo.ID
	repo.Status.CloneURLHTTP = grepo.CloneURL
	repo.Status.CloneURLSSH = grepo.SSHURL
	repo.Status.Phase = "Ready"
	meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
		Type:    "Ready",
		Status:  metav1.ConditionTrue,
		Reason:  "Provisioned",
		Message: fmt.Sprintf("repository %s/%s provisioned", repo.Spec.Owner, repo.Spec.Name),
	})
	if !equality.Semantic.DeepEqual(oldStatus, repo.Status) {
		return ctrl.Result{}, r.Status().Update(ctx, &repo)
	}
	return ctrl.Result{}, nil
}

func (r *RepositoryReconciler) newClientForRepo(ctx context.Context, repo *gitv1alpha1.Repository) (*gitea.Client, error) {
	var server gitv1alpha1.GitServer
	if err := r.Get(ctx, types.NamespacedName{Name: repo.Spec.ServerRef}, &server); err != nil {
		return nil, err
	}
	return NewGiteaClient(ctx, r.Client, r.Namespace, &server)
}

func (r *RepositoryReconciler) fail(ctx context.Context, repo *gitv1alpha1.Repository, reason string, err error) (ctrl.Result, error) {
	repo.Status.Phase = "Failed"
	meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
		Type:    "Ready",
		Status:  metav1.ConditionFalse,
		Reason:  reason,
		Message: err.Error(),
	})
	// Retry after a delay; the server may come back.
	return ctrl.Result{RequeueAfter: 30 * time.Second}, r.Status().Update(ctx, repo)
}

// SetupWithManager sets up the controller with the Manager.
func (r *RepositoryReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&gitv1alpha1.Repository{}).
		Named("repository").
		Complete(r)
}
