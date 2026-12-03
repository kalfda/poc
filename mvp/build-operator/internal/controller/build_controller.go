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

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	buildv1alpha1 "github.com/kalfda/build-operator/api/v1alpha1"
)

// BuildReconciler reconciles a Build object.
//
// INCREMENT 1 STUB: the PipelineRun emission (composed Containerfile,
// digest-pinned ARGs, test target before push, immutable tag) is the
// next increment. For now the Build records its provenance (inputs,
// source revision, observed kalf.yaml) and stays Pending.
type BuildReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=build.kalfda.org,resources=builds,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=build.kalfda.org,resources=builds/status,verbs=get;update;patch

func (r *BuildReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var build buildv1alpha1.Build
	if err := r.Get(ctx, req.NamespacedName, &build); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// TODO(next increment): emit the PipelineRun -
	//   * compose the two-part Containerfile (platform preamble from the
	//     Runtime CR + the function's ordered extension list, then the
	//     runtime's build Containerfile fetched from the toolkit image)
	//   * one --build-arg per named input, digest-pinned at creation
	//   * test target before the artifact; Build not Succeeded until green
	//   * push with an immutable tag; copy the image digest + PipelineRun
	//     ref into status
	if build.Status.State == "" {
		// patch only our fields: a full status update would clobber the
		// provenance the BuildSource controller writes concurrently
		patch := client.MergeFrom(build.DeepCopy())
		build.Status.State = buildv1alpha1.BuildPending
		if build.Status.InputSet == "" {
			build.Status.InputSet = build.Labels[buildv1alpha1.LabelInputSet]
		}
		if err := r.Status().Patch(ctx, &build, patch); err != nil {
			return ctrl.Result{}, err
		}
	}
	log.V(1).Info("build observed", "state", build.Status.State)
	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the manager.
func (r *BuildReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&buildv1alpha1.Build{}).
		Complete(r)
}
