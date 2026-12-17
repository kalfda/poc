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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	buildv1alpha1 "github.com/kalfda/build-operator/api/v1alpha1"
	servingv1alpha1 "github.com/kalfda/serving-operator/api/v1alpha1"
)

// seedFieldManager is the SSA field manager for the seeded Function:
// it owns ONLY what it writes (sourceRef, the degenerate selector,
// minScale, the ownerReference). config, credentials, minScale edits
// and buildRef are user-owned fields the operator never writes -
// field ownership is server-side-apply discipline from day one, so
// there is no phase in which a running function has no user-owned home
// for them.
const seedFieldManager = "kalfda/serving-operator/seed"

// BuildSourceSeedReconciler watches BuildSources and ensures each has
// one explicit, user-patchable seeded Function: a degenerate gate-less
// buildSelector on the source's identity branch, minScale 0,
// owner-referenced to the BuildSource.
//
// Deleting the BuildSource cascades to the seeded Function; a user
// deleting the Function stops serving while builds and history remain.
type BuildSourceSeedReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=build.kalfda.org,resources=buildsources,verbs=get;list;watch
// +kubebuilder:rbac:groups=build.kalfda.org,resources=buildsources/finalizers,verbs=update
// +kubebuilder:rbac:groups=kalfda.org,resources=functions,verbs=get;list;watch;create;update;patch;delete

func (r *BuildSourceSeedReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)

	var bs buildv1alpha1.BuildSource
	if err := r.Get(ctx, req.NamespacedName, &bs); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	seeded := &servingv1alpha1.Function{
		TypeMeta: metav1.TypeMeta{
			APIVersion: servingv1alpha1.GroupVersion.String(),
			Kind:       "Function",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      bs.Name,
			Namespace: bs.Namespace,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(&bs, buildv1alpha1.GroupVersion.WithKind("BuildSource")),
			},
		},
		Spec: servingv1alpha1.FunctionSpec{
			SourceRef:     bs.Name,
			BuildSelector: &servingv1alpha1.BuildSelector{}, // degenerate: newest Succeeded build
			MinScale:      0,
		},
	}

	// server-side apply: only the fields above are ours; a user editing
	// config/minScale/buildRef on the seeded Function is never fought
	if err := r.Patch(ctx, seeded, client.Apply,
		client.FieldOwner(seedFieldManager), client.ForceOwnership); err != nil {
		return ctrl.Result{}, err
	}
	log.V(1).Info("seeded Function ensured", "function", types.NamespacedName{Namespace: bs.Namespace, Name: bs.Name})
	return ctrl.Result{}, nil
}

// SetupWithManager registers the seeder with the manager.
func (r *BuildSourceSeedReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&buildv1alpha1.BuildSource{}).
		Named("buildsource-seed").
		Complete(r)
}
