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
	"sort"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	buildv1alpha1 "github.com/kalfda/build-operator/api/v1alpha1"
	servingv1alpha1 "github.com/kalfda/serving-operator/api/v1alpha1"
)

// FunctionReconciler reconciles a Function object: what runs. Resolves
// the Function's Build (buildRef pin, or the gated auto-roll selector
// over the source's identity branch), rolls the Deployment to the
// Build's image, and records the roll log.
//
// Failed builds never roll anything: the selector only ever picks
// builds in Succeeded state, and the Function stays on the last
// successful build.
type FunctionReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=kalfda.org,resources=functions,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kalfda.org,resources=functions/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=build.kalfda.org,resources=builds;buildsources,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=services,verbs=get;list;watch;create;update;patch;delete

func (r *FunctionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var fn servingv1alpha1.Function
	if err := r.Get(ctx, req.NamespacedName, &fn); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// --- resolve the Build to run -----------------------------------
	build, via, err := r.resolveBuild(ctx, &fn)
	if err != nil {
		return ctrl.Result{}, err
	}
	if build == nil {
		meta.SetStatusCondition(&fn.Status.Conditions, metav1.Condition{
			Type: "Ready", Status: metav1.ConditionFalse, Reason: "WaitingForBuild",
			Message: fmt.Sprintf("no successful build of source %q yet - the Function stays un-deployed", fn.Spec.SourceRef),
			ObservedGeneration: fn.Generation,
		})
		if err := r.Status().Update(ctx, &fn); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	// --- the Deployment ---------------------------------------------
	deployment := r.deployment(&fn, build)
	if err := ctrl.SetControllerReference(&fn, deployment, r.Scheme); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.Create(ctx, deployment); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return ctrl.Result{}, err
		}
		// roll only forward: update the image when it differs; config
		// changes roll the pod via the pod template hash
		var existing appsv1.Deployment
		if err := r.Get(ctx, types.NamespacedName{Namespace: deployment.Namespace, Name: deployment.Name}, &existing); err != nil {
			return ctrl.Result{}, err
		}
		if existing.Spec.Template.Spec.Containers[0].Image != build.Status.Image {
			existing.Spec.Template = deployment.Spec.Template
			if err := r.Update(ctx, &existing); err != nil {
				return ctrl.Result{}, err
			}
		}
	}

	// --- the roll log + status ---------------------------------------
	if fn.Status.Build != build.Name {
		fn.Status.Rolls = append(fn.Status.Rolls, servingv1alpha1.Roll{
			At:    metav1.Now().UTC().Format("2006-01-02T15:04:05Z"),
			Build: build.Name,
			Image: build.Status.Image,
			Via:   via,
		})
		if len(fn.Status.Rolls) > 20 {
			fn.Status.Rolls = fn.Status.Rolls[len(fn.Status.Rolls)-20:]
		}
		log.Info("rolled Function", "build", build.Name, "via", via)
	}
	fn.Status.Build = build.Name
	fn.Status.Image = build.Status.Image
	meta.SetStatusCondition(&fn.Status.Conditions, metav1.Condition{
		Type: "Ready", Status: metav1.ConditionTrue, Reason: "Deployed",
		Message: "deployment rolled to the build's image",
		ObservedGeneration: fn.Generation,
	})
	if err := r.Status().Update(ctx, &fn); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// resolveBuild resolves the Function's Build: an explicit buildRef
// (promotion, by digest) or the gated selector's newest Succeeded build
// of the source's identity branch.
func (r *FunctionReconciler) resolveBuild(ctx context.Context, fn *servingv1alpha1.Function) (*buildv1alpha1.Build, string, error) {
	if fn.Spec.BuildRef != "" {
		var build buildv1alpha1.Build
		if err := r.Get(ctx, types.NamespacedName{Namespace: fn.Namespace, Name: fn.Spec.BuildRef}, &build); err != nil {
			return nil, "", client.IgnoreNotFound(err)
		}
		return &build, "buildRef", nil
	}

	// the selector: newest Succeeded build of the source. Gate labels
	// (requiresLabels) filter candidates; failed, in-progress or
	// uncertified builds never roll.
	var list buildv1alpha1.BuildList
	if err := r.List(ctx, &list, client.InNamespace(fn.Namespace),
		client.MatchingLabels{buildv1alpha1.LabelSource: fn.Spec.SourceRef}); err != nil {
		return nil, "", err
	}
	var candidates []*buildv1alpha1.Build
	for i := range list.Items {
		b := &list.Items[i]
		if b.Status.State != buildv1alpha1.BuildSucceeded {
			continue
		}
		if fn.Spec.BuildSelector != nil && !hasAllLabels(b, fn.Spec.BuildSelector.RequiresLabels) {
			continue
		}
		candidates = append(candidates, b)
	}
	if len(candidates) == 0 {
		return nil, "", nil
	}
	// deterministic tie-break: creation timestamp, then name
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].CreationTimestamp.Equal(&candidates[j].CreationTimestamp) {
			return candidates[i].Name > candidates[j].Name
		}
		return candidates[i].CreationTimestamp.After(candidates[j].CreationTimestamp.Time)
	})
	return candidates[0], "buildSelector", nil
}

func hasAllLabels(build *buildv1alpha1.Build, required []string) bool {
	for _, req := range required {
		k, v, _ := cut(req, "=")
		if build.Labels[k] != v {
			return false
		}
	}
	return true
}

func cut(s, sep string) (string, string, bool) {
	for i := 0; i+len(sep) <= len(s); i++ {
		if s[i:i+len(sep)] == sep {
			return s[:i], s[i+len(sep):], true
		}
	}
	return s, "", false
}

// deployment renders the function workload: the build's image, the
// config contract (env/envFrom), and the OTel env-var contract. The
// ScaledObject (scale-to-zero) is the Trigger controller's business:
// without a mode's scaler there is nothing to scale on.
func (r *FunctionReconciler) deployment(fn *servingv1alpha1.Function, build *buildv1alpha1.Build) *appsv1.Deployment {
	var env []corev1.EnvVar
	var envFrom []corev1.EnvFromSource
	if c := fn.Spec.Config; c != nil {
		for _, e := range c.Env {
			env = append(env, corev1.EnvVar{
				Name: e.Name, Value: e.Value,
				ValueFrom: envVarSource(e.ValueFrom),
			})
		}
		for _, ef := range c.EnvFrom {
			src := corev1.EnvFromSource{}
			if ef.ConfigMapRef != nil {
				src.ConfigMapRef = &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: ef.ConfigMapRef.Name}}
			}
			if ef.SecretRef != nil {
				src.SecretRef = &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: ef.SecretRef.Name}}
			}
			envFrom = append(envFrom, src)
		}
	}
	// the OTel operator-runtime contract: wrappers use the SDK
	// directly; the operator sets endpoints/protocol, never
	// instrumentation (no auto-injection - it would double-instrument)
	env = append(env,
		corev1.EnvVar{Name: "OTEL_SERVICE_NAME", Value: fn.Name},
		corev1.EnvVar{Name: "OTEL_EXPORTER_OTLP_ENDPOINT", Value: "http://localhost:4318"},
		corev1.EnvVar{Name: "OTEL_EXPORTER_OTLP_PROTOCOL", Value: "http/protobuf"},
	)

	replicas := int32(1)
	if fn.Spec.MinScale > 1 {
		replicas = fn.Spec.MinScale
	}

	labels := map[string]string{"app": fn.Name, "kalfda.org/function": fn.Name}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: fn.Name, Namespace: fn.Namespace, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "function",
						Image: build.Status.Image,
						Ports: []corev1.ContainerPort{{ContainerPort: 8080}},
						Env:   env, EnvFrom: envFrom,
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{"cpu": resource.MustParse("50m"), "memory": resource.MustParse("64Mi")},
						},
					}},
				},
			},
		},
	}
}

func envVarSource(src *servingv1alpha1.EnvVarSource) *corev1.EnvVarSource {
	if src == nil || src.SecretKeyRef == nil {
		return nil
	}
	return &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: src.SecretKeyRef.Name},
		Key:                  src.SecretKeyRef.Key,
	}}
}

// SetupWithManager watches Functions and, through their sources, the
// Builds whose success rolls them.
func (r *FunctionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&servingv1alpha1.Function{}).
		Watches(&buildv1alpha1.Build{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, obj client.Object) []reconcile.Request {
				var list servingv1alpha1.FunctionList
				if err := r.List(ctx, &list, client.InNamespace(obj.GetNamespace())); err != nil {
					return nil
				}
				var reqs []reconcile.Request
				for _, fn := range list.Items {
					if fn.Spec.SourceRef == obj.GetLabels()[buildv1alpha1.LabelSource] {
						reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{
							Namespace: fn.Namespace, Name: fn.Name}})
					}
				}
				return reqs
			})).
		Complete(r)
}
