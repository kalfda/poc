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
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	dynamicclient "k8s.io/client-go/dynamic"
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
	// Dynamic applies KEDA ScaledObjects (keda.sh/v1alpha1).
	Dynamic dynamicclient.Interface
}

// +kubebuilder:rbac:groups=kalfda.org,resources=functions,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kalfda.org,resources=functions/finalizers,verbs=update

// the ScaledObject is applied via the dynamic client (SSA)
// +kubebuilder:rbac:groups=keda.sh,resources=scaledobjects,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keda.sh,resources=scaledobjects/finalizers,verbs=update
// +kubebuilder:rbac:groups=kalfda.org,resources=functions/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=build.kalfda.org,resources=builds;buildsources,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=serviceaccounts,verbs=get;list;watch;create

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

	// --- the wiring inputs: Triggers (mode + source) and Credentials ---
	triggers, err := r.triggersFor(ctx, &fn)
	if err != nil {
		return ctrl.Result{}, err
	}
	var trigger *servingv1alpha1.Trigger
	for i := range triggers {
		// only a validated, authorized Trigger is wiring material: one
		// whose Ready condition is False (function missing, source not
		// permitted, credential missing) must never reach the pod -
		// the unauthorized-Trigger failure path depends on this
		if c := meta.FindStatusCondition(triggers[i].Status.Conditions, "Ready"); c == nil || c.Status != metav1.ConditionTrue {
			continue
		}
		trigger = &triggers[i] // phase 1: one Trigger per function
		break
	}
	credentials, err := r.credentialsFor(ctx, &fn)
	if err != nil {
		return ctrl.Result{}, err
	}

	// --- the Deployment ---------------------------------------------
	deployment := r.deployment(ctx, &fn, build, trigger, credentials)
	if err := ctrl.SetControllerReference(&fn, deployment, r.Scheme); err != nil {
		return ctrl.Result{}, err
	}
	// the IRSA service account (gives the projected token its sub
	// identity; the IAM role's trust policy matches it)
	if deployment.Spec.Template.Spec.ServiceAccountName == fn.Name {
		sa := &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{Name: fn.Name, Namespace: fn.Namespace},
		}
		if err := r.Create(ctx, sa); err != nil && !apierrors.IsAlreadyExists(err) {
			return ctrl.Result{}, err
		}
	}
	if err := r.Create(ctx, deployment); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return ctrl.Result{}, err
		}
		// roll the pod template when it differs: a new build image, a
		// config change, an added adapter sidecar or credential wiring -
		// all roll through the template hash
		var existing appsv1.Deployment
		if err := r.Get(ctx, types.NamespacedName{Namespace: deployment.Namespace, Name: deployment.Name}, &existing); err != nil {
			return ctrl.Result{}, err
		}
		if !apiequality.Semantic.DeepEqual(existing.Spec.Template, deployment.Spec.Template) {
			existing.Spec.Template = deployment.Spec.Template
			if err := r.Update(ctx, &existing); err != nil {
				return ctrl.Result{}, err
			}
		}
	}

	// --- the KEDA ScaledObject: the mode's scaler ---------------------
	// queue modes scale on queue depth, to and from zero. The scaler
	// authenticates via the kalfda-keda-aws TriggerAuthentication
	// (cluster policy: KEDA's operator cannot assume per-function IRSA).
	if trigger != nil && trigger.Spec.Source != nil && trigger.Spec.Source.Ref != "" {
		so := scaledObjectManifest(&fn, trigger)
		if err := ctrl.SetControllerReference(&fn, so, r.Scheme); err != nil {
			return ctrl.Result{}, err
		}
		if _, err := r.Dynamic.Resource(scaledObjectGVR).Namespace(fn.Namespace).
			Apply(ctx, fn.Name, so, metav1.ApplyOptions{FieldManager: "kalfda/serving-operator", Force: true}); err != nil {
			return ctrl.Result{}, err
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
// triggersFor lists the Triggers bound to this Function (the wiring
// target is an explicit spec edge: spec.functionRef).
func (r *FunctionReconciler) triggersFor(ctx context.Context, fn *servingv1alpha1.Function) ([]servingv1alpha1.Trigger, error) {
	var list servingv1alpha1.TriggerList
	if err := r.List(ctx, &list, client.InNamespace(fn.Namespace)); err != nil {
		return nil, err
	}
	var out []servingv1alpha1.Trigger
	for _, t := range list.Items {
		if t.Spec.FunctionRef == fn.Name {
			out = append(out, t)
		}
	}
	return out, nil
}

// credentialsFor resolves the Function's credential references.
func (r *FunctionReconciler) credentialsFor(ctx context.Context, fn *servingv1alpha1.Function) ([]servingv1alpha1.Credential, error) {
	var out []servingv1alpha1.Credential
	for _, ref := range fn.Spec.Credentials {
		if ref.Ref == nil {
			continue
		}
		var cred servingv1alpha1.Credential
		if err := r.Get(ctx, types.NamespacedName{Namespace: fn.Namespace, Name: ref.Ref.Name}, &cred); err != nil {
			if apierrors.IsNotFound(err) {
				continue // the Trigger/Function conditions surface it
			}
			return nil, err
		}
		out = append(out, cred)
	}
	return out, nil
}

// defaultEventtype reads the source's observed kalf.yaml for the
// binding's default eventtype (exactly one eventtype -> the adapter's
// EVENTTYPE default; multiple require the ce-type message attribute).
func (r *FunctionReconciler) defaultEventtype(ctx context.Context, fn *servingv1alpha1.Function) string {
	var bs buildv1alpha1.BuildSource
	if err := r.Get(ctx, types.NamespacedName{Namespace: fn.Namespace, Name: fn.Spec.SourceRef}, &bs); err != nil {
		return ""
	}
	if ets := bs.Status.Kalf.EventTypes; len(ets) == 1 {
		return ets[0]
	}
	return ""
}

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
func (r *FunctionReconciler) deployment(ctx context.Context, fn *servingv1alpha1.Function, build *buildv1alpha1.Build, trigger *servingv1alpha1.Trigger, credentials []servingv1alpha1.Credential) *appsv1.Deployment {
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

	containers := []corev1.Container{{
		Name:  "function",
		Image: build.Status.Image,
		Ports: []corev1.ContainerPort{{ContainerPort: 8080}},
		Env:   env, EnvFrom: envFrom,
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{"cpu": resource.MustParse("50m"), "memory": resource.MustParse("64Mi")},
		},
	}}
	volumes := []corev1.Volume{}
	saName := "default"

	// the adapter sidecar: the universal fallback for the Trigger's mode
	if trigger != nil && trigger.Spec.Source != nil && trigger.Spec.Source.Ref != "" {
		var mode servingv1alpha1.InvocationMode
		if err := r.Get(ctx, types.NamespacedName{Name: trigger.Spec.InvocationMode}, &mode); err == nil && mode.Spec.Adapter != "" {
			adapterEnv := []corev1.EnvVar{
				{Name: "QUEUE_URL", Value: trigger.Spec.Source.Ref},
				{Name: "AWS_REGION", Value: regionFromQueueURL(trigger.Spec.Source.Ref)},
			}
			if et := r.defaultEventtype(ctx, fn); et != "" {
				adapterEnv = append(adapterEnv, corev1.EnvVar{Name: "EVENTTYPE", Value: et})
			}
			containers = append(containers, corev1.Container{
				Name: "adapter", Image: mode.Spec.Adapter, Env: adapterEnv,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{"cpu": resource.MustParse("10m"), "memory": resource.MustParse("32Mi")},
				},
			})
		}
	}

	// aws-irsa credentials: the operator projects the web-identity token
	// itself (no EKS webhook dependency) - the SDK exchanges it natively.
	// Injected after the adapter so every container in the pod (function
	// and adapter alike) shares the same identity.
	for _, cred := range credentials {
		if cred.Spec.Kind != "aws-irsa" || cred.Spec.RoleArn == "" {
			continue
		}
		saName = fn.Name // a dedicated SA gives the token its sub identity
		volumes = append(volumes, corev1.Volume{
			Name: "aws-irsa-token",
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{
					ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
						Path: "aws-irsa", Audience: "sts.amazonaws.com", ExpirationSeconds: ptr(int64(86400)),
					},
				}},
			}},
		})
		for i := range containers {
			containers[i].Env = append(containers[i].Env,
				corev1.EnvVar{Name: "AWS_ROLE_ARN", Value: cred.Spec.RoleArn},
				corev1.EnvVar{Name: "AWS_WEB_IDENTITY_TOKEN_FILE", Value: "/var/run/secrets/tokens/aws-irsa"},
			)
			containers[i].VolumeMounts = append(containers[i].VolumeMounts,
				corev1.VolumeMount{Name: "aws-irsa-token", MountPath: "/var/run/secrets/tokens", ReadOnly: true},
			)
		}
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
					ServiceAccountName: saName,
					Containers:         containers,
					Volumes:            volumes,
				},
			},
		},
	}
}

// regionFromQueueURL extracts the region from an SQS queue URL
// (https://sqs.<region>.amazonaws.com/...).
func regionFromQueueURL(queueURL string) string {
	if i := strings.Index(queueURL, "sqs."); i >= 0 {
		rest := queueURL[i+4:]
		if j := strings.Index(rest, "."); j > 0 {
			return rest[:j]
		}
	}
	return ""
}

func ptr[T any](v T) *T { return &v }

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
var scaledObjectGVR = schema.GroupVersionResource{Group: "keda.sh", Version: "v1alpha1", Resource: "scaledobjects"}

// scaledObjectManifest renders the KEDA ScaledObject for a queue-mode
// Trigger: min from the Function's minScale, scaling on queue depth.
func scaledObjectManifest(fn *servingv1alpha1.Function, trigger *servingv1alpha1.Trigger) *unstructured.Unstructured {
	minScale := fn.Spec.MinScale
	so := &unstructured.Unstructured{Object: map[string]interface{}{}}
	so.SetAPIVersion("keda.sh/v1alpha1")
	so.SetKind("ScaledObject")
	so.SetName(fn.Name)
	so.SetNamespace(fn.Namespace)
	unstructured.SetNestedMap(so.Object, map[string]interface{}{
		"scaleTargetRef": map[string]interface{}{
			"name": fn.Name, "kind": "Deployment", "apiVersion": "apps/v1",
		},
		"minReplicaCount": int64(minScale),
		"maxReplicaCount": int64(10),
		"triggers": []interface{}{map[string]interface{}{
			"type": "aws-sqs-queue",
			"metadata": map[string]interface{}{
				"queueURL":  trigger.Spec.Source.Ref,
				"awsRegion": regionFromQueueURL(trigger.Spec.Source.Ref),
			},
			"authenticationRef": map[string]interface{}{
				"name": "kalfda-keda-aws", "kind": "TriggerAuthentication",
			},
		}},
		"advanced": map[string]interface{}{
			// the KEDA scaler poll is the dominant cold-start term
			"horizontalPodAutoscalerConfig": map[string]interface{}{
				"behavior": map[string]interface{}{
					"scaleDown": map[string]interface{}{"stabilizationWindowSeconds": int64(30)},
				},
			},
		},
	}, "spec")
	return so
}

func (r *FunctionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Dynamic == nil {
		d, err := dynamicclient.NewForConfig(mgr.GetConfig())
		if err != nil {
			return err
		}
		r.Dynamic = d
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&servingv1alpha1.Function{}).
		Watches(&servingv1alpha1.Trigger{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, obj client.Object) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{
					Namespace: obj.GetNamespace(), Name: obj.(*servingv1alpha1.Trigger).Spec.FunctionRef}}}
			})).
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
