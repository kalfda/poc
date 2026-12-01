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

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	gitv1alpha1 "github.com/kalfda/git-poc/api/v1alpha1"
)

// GitServerReconciler reconciles a GitServer object: it verifies that the
// server is reachable and the admin credentials work.
type GitServerReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Namespace is the operator namespace, where the admin secrets live.
	Namespace string
}

// +kubebuilder:rbac:groups=git.kalfda.org,resources=gitservers,verbs=get;list;watch
// +kubebuilder:rbac:groups=git.kalfda.org,resources=gitservers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

func (r *GitServerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)

	var server gitv1alpha1.GitServer
	if err := r.Get(ctx, req.NamespacedName, &server); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	oldStatus := server.Status
	c, err := NewGiteaClient(ctx, r.Client, r.Namespace, &server)
	if err != nil {
		meta.SetStatusCondition(&server.Status.Conditions, metav1.Condition{
			Type:    "Ready",
			Status:  metav1.ConditionFalse,
			Reason:  "CredentialsUnavailable",
			Message: err.Error(),
		})
		if !equality.Semantic.DeepEqual(oldStatus, server.Status) {
			return ctrl.Result{}, r.Status().Update(ctx, &server)
		}
		return ctrl.Result{}, nil
	}

	version, err := c.GetVersion(ctx)
	if err != nil {
		meta.SetStatusCondition(&server.Status.Conditions, metav1.Condition{
			Type:    "Ready",
			Status:  metav1.ConditionFalse,
			Reason:  "ServerUnreachable",
			Message: err.Error(),
		})
		log.Error(err, "git server unreachable")
		if !equality.Semantic.DeepEqual(oldStatus, server.Status) {
			return ctrl.Result{}, r.Status().Update(ctx, &server)
		}
		return ctrl.Result{}, nil
	}

	server.Status.Version = version
	meta.SetStatusCondition(&server.Status.Conditions, metav1.Condition{
		Type:    "Ready",
		Status:  metav1.ConditionTrue,
		Reason:  "ServerReachable",
		Message: "git server reachable, admin credentials valid",
	})
	if !equality.Semantic.DeepEqual(oldStatus, server.Status) {
		return ctrl.Result{}, r.Status().Update(ctx, &server)
	}
	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *GitServerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&gitv1alpha1.GitServer{}).
		Named("gitserver").
		Complete(r)
}
