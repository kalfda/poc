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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	dynamicclient "k8s.io/client-go/dynamic"

	buildv1alpha1 "github.com/kalfda/build-operator/api/v1alpha1"
	"github.com/kalfda/build-operator/internal/compose"
	"github.com/kalfda/build-operator/internal/registry"
)

// BuildReconciler reconciles a Build object: emits the PipelineRun that
// turns the recorded (source revision, resolved input digests) pair
// into a tested function image, and copies the results back into the
// Build's status.
//
// The composed Containerfile is byte-identical to what `kalf build`
// renders locally (internal/compose vs the kalf CLI's renderer); image
// inputs are resolved to digests at PipelineRun-creation time, so tags
// never float inside the build; the test target builds before the
// artifact (Build not Succeeded until green); the push uses an
// immutable tag (the Build name).
type BuildReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// APIReader: uncached reads (Secrets) - see BuildSourceReconciler
	APIReader client.Reader

	// Registry resolves tags to digests and reads files from image layers.
	Registry *registry.Client
	// Dynamic talks to PipelineRuns (tekton.dev/v1) without a typed scheme.
	Dynamic dynamicclient.Interface
}

// +kubebuilder:rbac:groups=build.kalfda.org,resources=builds,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=build.kalfda.org,resources=builds/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=build.kalfda.org,resources=runtimes;extensions;buildsources,verbs=get;list;watch
// +kubebuilder:rbac:groups=tekton.dev,resources=pipelineruns,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=persistentvolumeclaims,verbs=create;get;list;watch;delete
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;delete

var pipelineRunGVR = schema.GroupVersionResource{Group: "tekton.dev", Version: "v1", Resource: "pipelineruns"}

func (r *BuildReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var build buildv1alpha1.Build
	if err := r.Get(ctx, req.NamespacedName, &build); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if build.Status.State == buildv1alpha1.BuildSucceeded || build.Status.State == buildv1alpha1.BuildFailed {
		return ctrl.Result{}, nil // terminal: the attempt record is immutable
	}

	// --- poll an existing PipelineRun ---------------------------------
	if build.Status.PipelineRun != "" {
		return r.pollPipelineRun(ctx, &build)
	}

	// --- emit ----------------------------------------------------------
	// 1. the BuildSource: clone URL + git credentials
	var bs buildv1alpha1.BuildSource
	if err := r.Get(ctx, types.NamespacedName{Namespace: build.Namespace, Name: build.Spec.SourceRef}, &bs); err != nil {
		return ctrl.Result{}, fmt.Errorf("buildsource %s not found: %w", build.Spec.SourceRef, err)
	}
	cloneURL, username, password, requeue, err := resolveRepository(ctx, r.Client, r.APIReader, &bs)
	if err != nil || requeue {
		if requeue {
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		return ctrl.Result{}, err
	}

	// 2. the Runtime CR (for the build Containerfile path). The
	// provenance (observed kalf.yaml) is written by the BuildSource
	// controller right after creating the Build - wait for it.
	if build.Status.Kalf.Runtime == "" {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	var runtimes buildv1alpha1.RuntimeList
	if err := r.List(ctx, &runtimes, client.MatchingLabels{"kalfda.org/runtime-name": build.Status.Kalf.Runtime}); err != nil {
		return ctrl.Result{}, err
	}
	var runtimeCR *buildv1alpha1.Runtime
	for i := range runtimes.Items {
		if runtimes.Items[i].Spec.Default {
			runtimeCR = &runtimes.Items[i]
		}
	}
	if runtimeCR == nil {
		return ctrl.Result{}, fmt.Errorf("runtime %q not found for build %s", build.Status.Kalf.Runtime, build.Name)
	}

	// 3. resolve every input to a digest (tags never float inside the
	// build). Registry-route refs are normalized to the in-cluster
	// service host: build pods pull through the internal registry.
	resolved := map[string]string{}
	for key, ref := range build.Status.Inputs {
		digest, err := r.Registry.Resolve(ctx, ref)
		if err != nil {
			log.Error(err, "input digest resolution failed", "input", key, "ref", ref)
			return ctrl.Result{RequeueAfter: 60 * time.Second}, nil // registry may be temporarily unreachable
		}
		resolved[key] = digest
	}
	toolkitRef := resolved["runtime/toolkit"]
	if toolkitRef == "" {
		return ctrl.Result{}, fmt.Errorf("no runtime/toolkit input recorded on build %s", build.Name)
	}

	// 4. the runtime's build Containerfile - read from the toolkit image
	// (a plain registry/layer read; the image is never executed)
	cfPath := runtimeCR.Spec.Containerfile
	if cfPath == "" {
		cfPath = "/opt/kalfda/Containerfile"
	}
	runtimeCF, err := r.Registry.ExtractFile(ctx, toolkitRef, cfPath)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("extract %s from %s: %w", cfPath, toolkitRef, err)
	}

	// 5. compose the two-part Containerfile (the same bytes kalf renders)
	toolkitRef = normalizeRegistryRef(toolkitRef)
	var args []compose.BuildArg
	for key, digest := range resolved {
		digest = normalizeRegistryRef(digest)
		args = append(args, compose.BuildArg{Name: compose.ArgName(key), Ref: digest})
		resolved[key] = digest // record what the build actually used
	}
	containerfile := compose.Render(toolkitRef, args, string(runtimeCF))

	// 6. the git auth secret for the clone task (git-clone's basic-auth
	// workspace wants .git-credentials/.gitconfig)
	gitSecret, err := r.ensureGitAuthSecret(ctx, &build, cloneURL, username, password)
	if err != nil {
		return ctrl.Result{}, err
	}

	// 7. destination: the internal registry, immutable tag = Build name
	destination := fmt.Sprintf("image-registry.openshift-image-registry.svc:5000/%s/%s:%s",
		build.Namespace, build.Spec.SourceRef, build.Name)

	// 8. the source workspace PVC (cloned sources must survive across
	// the task pods; owner-ref'd to the Build so it is GC'd with it)
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:            build.Name + "-source",
			Namespace:       build.Namespace,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(&build, buildv1alpha1.GroupVersion.WithKind("Build"))},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{"storage": resource.MustParse("1Gi")}},
		},
	}
	if err := r.Create(ctx, pvc); err != nil && !apierrors.IsAlreadyExists(err) {
		return ctrl.Result{}, err
	}

	// 9. emit the PipelineRun
	buildArgs := make([]interface{}, 0, len(args))
	for _, a := range args {
		buildArgs = append(buildArgs, a.Name+"="+a.Ref)
	}
	branch := ""
	if build.Spec.Source != nil {
		branch = build.Spec.Source.Ref
	}
	pr := pipelineRunManifest(&build, destination, cloneURL, branch, containerfile, buildArgs, gitSecret)
	if _, err := r.Dynamic.Resource(pipelineRunGVR).Namespace(build.Namespace).
		Create(ctx, pr, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return ctrl.Result{}, err
	}

	// 10. record: state Running, the PipelineRun, the resolved digests
	patch := client.MergeFrom(build.DeepCopy())
	build.Status.State = buildv1alpha1.BuildRunning
	build.Status.PipelineRun = build.Name
	build.Status.Image = destination
	build.Status.Inputs = resolved
	if err := r.Status().Patch(ctx, &build, patch); err != nil {
		return ctrl.Result{}, err
	}
	log.Info("PipelineRun emitted", "pipelineRun", build.Name, "destination", destination, "inputs", len(resolved))
	return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
}

// pollPipelineRun copies the PipelineRun's outcome into the Build.
func (r *BuildReconciler) pollPipelineRun(ctx context.Context, build *buildv1alpha1.Build) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	pr, err := r.Dynamic.Resource(pipelineRunGVR).Namespace(build.Namespace).
		Get(ctx, build.Status.PipelineRun, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			// the PipelineRun vanished (deleted Build resurrected?): re-emit
			build.Status.PipelineRun = ""
			return ctrl.Result{Requeue: true}, r.Status().Update(ctx, build)
		}
		return ctrl.Result{}, err
	}

	conditions, _, _ := unstructured.NestedSlice(pr.Object, "status", "conditions")
	for _, c := range conditions {
		cond, ok := c.(map[string]interface{})
		if !ok || cond["type"] != "Succeeded" {
			continue
		}
		switch cond["status"] {
		case "True":
			patch := client.MergeFrom(build.DeepCopy())
			build.Status.State = buildv1alpha1.BuildSucceeded
			build.Status.Image = withDigest(build.Status.Image, pr)
			meta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{
				Type: "Succeeded", Status: metav1.ConditionTrue, Reason: "PipelineRunSucceeded",
				Message: "image built and pushed (tests passed)", ObservedGeneration: build.Generation,
			})
			if err := r.Status().Patch(ctx, build, patch); err != nil {
				return ctrl.Result{}, err
			}
			log.Info("Build succeeded", "image", build.Status.Image)
			return ctrl.Result{}, nil
		case "False":
			patch := client.MergeFrom(build.DeepCopy())
			build.Status.State = buildv1alpha1.BuildFailed
			meta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{
				Type: "Failed", Status: metav1.ConditionTrue, Reason: "PipelineRunFailed",
				Message: fmt.Sprint(cond["message"]), ObservedGeneration: build.Generation,
			})
			if err := r.Status().Patch(ctx, build, patch); err != nil {
				return ctrl.Result{}, err
			}
			log.Info("Build failed", "message", cond["message"])
			return ctrl.Result{}, nil
		}
	}
	return ctrl.Result{RequeueAfter: 15 * time.Second}, nil // still running
}

// normalizeRegistryRef rewrites the registry's external default-route
// host to the in-cluster service host, so build pods pull and push
// through the internal registry (covered by the push secret / SA
// dockercfg).
func normalizeRegistryRef(ref string) string {
	if i := strings.Index(ref, "/"); i > 0 {
		if host := ref[:i]; strings.Contains(host, "default-route-openshift-image-registry") {
			return "image-registry.openshift-image-registry.svc:5000" + ref[i:]
		}
	}
	return ref
}

// withDigest appends the buildah-reported IMAGE_DIGEST to the image ref
// when the PipelineRun exposes it (task results).
func withDigest(image string, pr *unstructured.Unstructured) string {
	taskRuns, _, _ := unstructured.NestedSlice(pr.Object, "status", "taskRuns")
	for _, tr := range taskRuns {
		results, ok := tr.(map[string]interface{})["results"].(map[string]interface{})
		if !ok {
			continue
		}
		if d, ok := results["IMAGE_DIGEST"].(string); ok && d != "" {
			if i := strings.Index(image, ":"); i > 0 && !strings.Contains(image, "@") {
				return image[:strings.LastIndex(image, ":")] + "@" + d
			}
		}
	}
	return image
}

// ensureGitAuthSecret creates (idempotently) the git-clone basic-auth
// secret for this Build's repository credentials.
func (r *BuildReconciler) ensureGitAuthSecret(ctx context.Context, build *buildv1alpha1.Build, cloneURL, username, password string) (string, error) {
	name := build.Name + "-git-auth"
	host := cloneURL
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       build.Namespace,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(build, buildv1alpha1.GroupVersion.WithKind("Build"))},
		},
		StringData: map[string]string{
			".gitconfig": fmt.Sprintf("[credential %q]\n\thelper = store\n", "http://"+host),
			".git-credentials": fmt.Sprintf("http://%s:%s@%s\n", username, password, host),
		},
	}
	if err := r.Create(ctx, secret); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", err
	}
	return name, nil
}

// pipelineRunManifest builds the PipelineRun as an unstructured object:
// git-clone -> write-containerfile (the composed two-part Containerfile)
// -> buildah (BUILD_ARGS digest-pinned, test target before push, the
// buildah task runs the whole multi-stage build).
func pipelineRunManifest(build *buildv1alpha1.Build, destination, cloneURL, branch, containerfile string, buildArgs []interface{}, gitSecret string) *unstructured.Unstructured {
	// heredoc-safe: the script uses a quoted delimiter, so $ in the
	// Containerfile (${base} etc.) is never interpolated by the shell
	script := "#!/bin/sh\ncat > \"$(workspaces.source.path)/Containerfile\" <<'KALFDA_CONTAINERFILE'\n" +
		containerfile +
		"KALFDA_CONTAINERFILE\necho '--- composed Containerfile ---'\ncat \"$(workspaces.source.path)/Containerfile\"\n"

	pr := &unstructured.Unstructured{Object: map[string]interface{}{}}
	pr.SetAPIVersion("tekton.dev/v1")
	pr.SetKind("PipelineRun")
	pr.SetName(build.Name)
	pr.SetNamespace(build.Namespace)
	pr.SetLabels(map[string]string{"build.kalfda.org/build": build.Name})
	pr.SetOwnerReferences([]metav1.OwnerReference{
		*metav1.NewControllerRef(build, buildv1alpha1.GroupVersion.WithKind("Build")),
	})

	unstructured.SetNestedMap(pr.Object, map[string]interface{}{
		"serviceAccountName": "pipeline",
		"workspaces": []interface{}{
			map[string]interface{}{
				"name": "source",
				// a PVC the operator created (volumeClaimTemplate PVCs
				// were not materialized by this Tekton version's
				// controller; the Build owns this one, GC'd with it)
				"persistentVolumeClaim": map[string]interface{}{"claimName": build.Name + "-source"},
			},
			map[string]interface{}{"name": "git-auth", "secret": map[string]interface{}{"secretName": gitSecret}},
			map[string]interface{}{"name": "dockerconfig", "secret": map[string]interface{}{"secretName": "kalfda-push"}},
		},
		"params": []interface{}{
			map[string]interface{}{"name": "url", "value": cloneURL},
			map[string]interface{}{"name": "revision", "value": branch},
			map[string]interface{}{"name": "image", "value": destination},
			map[string]interface{}{"name": "containerfile", "value": script},
			map[string]interface{}{"name": "build-args", "value": buildArgs},
		},
		"pipelineSpec": map[string]interface{}{
			"params": []interface{}{
				map[string]interface{}{"name": "url"},
				map[string]interface{}{"name": "revision"},
				map[string]interface{}{"name": "image"},
				map[string]interface{}{"name": "containerfile"},
				map[string]interface{}{"name": "build-args", "type": "array"},
			},
			"workspaces": []interface{}{
				map[string]interface{}{"name": "source"},
				map[string]interface{}{"name": "git-auth"},
				map[string]interface{}{"name": "dockerconfig"},
			},
			"tasks": []interface{}{
				map[string]interface{}{
					"name": "fetch-source",
					"taskRef": map[string]interface{}{
						"name": "git-clone", "kind": "Task",
					},
					"workspaces": []interface{}{
						map[string]interface{}{"name": "output", "workspace": "source"},
						map[string]interface{}{"name": "basic-auth", "workspace": "git-auth"},
					},
					"params": []interface{}{
						map[string]interface{}{"name": "URL", "value": "$(params.url)"},
						map[string]interface{}{"name": "REVISION", "value": "$(params.revision)"},
						map[string]interface{}{"name": "SUBDIRECTORY", "value": ""},
						map[string]interface{}{"name": "DEPTH", "value": "1"},
					},
				},
				map[string]interface{}{
					"name": "write-containerfile",
					// strictly after the clone: git-clone's DELETE_EXISTING
					// cleanup would wipe a Containerfile written in parallel
					"runAfter": []interface{}{"fetch-source"},
					"params": []interface{}{
						map[string]interface{}{"name": "containerfile", "value": "$(params.containerfile)"},
					},
					"workspaces": []interface{}{
						map[string]interface{}{"name": "source", "workspace": "source"},
					},
					"taskSpec": map[string]interface{}{
						"params": []interface{}{
							map[string]interface{}{"name": "containerfile", "type": "string"},
						},
						"steps": []interface{}{
							map[string]interface{}{
								"name":  "write",
								"image": "registry.access.redhat.com/ubi9/ubi-micro:latest",
								"script": "$(params.containerfile)",
							},
						},
					},
				},
				// the test target builds BEFORE the artifact: buildah only
				// builds stages the final target references, so the test
				// stage needs its own (push-skipped) invocation. A Build
				// is not Succeeded until its tests pass.
				map[string]interface{}{
					"name":     "test",
					"runAfter": []interface{}{"write-containerfile"},
					"taskRef":  map[string]interface{}{"name": "buildah", "kind": "Task"},
					"workspaces": []interface{}{
						map[string]interface{}{"name": "source", "workspace": "source"},
					},
					"params": []interface{}{
						map[string]interface{}{"name": "IMAGE", "value": "$(params.image)-test"},
						map[string]interface{}{"name": "DOCKERFILE", "value": "Containerfile"},
						map[string]interface{}{"name": "CONTEXT", "value": "."},
						map[string]interface{}{"name": "BUILD_ARGS", "value": []interface{}{"$(params.build-args[*])"}},
						map[string]interface{}{"name": "TLS_VERIFY", "value": "false"},
						map[string]interface{}{"name": "SKIP_PUSH", "value": "true"},
						map[string]interface{}{"name": "BUILD_EXTRA_ARGS", "value": "--target=test"},
					},
				},
				map[string]interface{}{
					"name":     "build",
					"runAfter": []interface{}{"test"},
					"taskRef":  map[string]interface{}{"name": "buildah", "kind": "Task"},
					"workspaces": []interface{}{
						map[string]interface{}{"name": "source", "workspace": "source"},
						map[string]interface{}{"name": "dockerconfig", "workspace": "dockerconfig"},
					},
					"params": []interface{}{
						map[string]interface{}{"name": "IMAGE", "value": "$(params.image)"},
						map[string]interface{}{"name": "DOCKERFILE", "value": "Containerfile"},
						map[string]interface{}{"name": "CONTEXT", "value": "."},
						map[string]interface{}{"name": "BUILD_ARGS", "value": []interface{}{"$(params.build-args[*])"}},
						map[string]interface{}{"name": "TLS_VERIFY", "value": "false"},
					},
				},
			},
		},
	}, "spec")
	return pr
}

// SetupWithManager sets up the controller with the manager.
func (r *BuildReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Registry == nil {
		r.Registry = registry.New()
	}
	if r.Dynamic == nil {
		d, err := dynamicclient.NewForConfig(mgr.GetConfig())
		if err != nil {
			return err
		}
		r.Dynamic = d
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&buildv1alpha1.Build{}).
		Complete(r)
}
