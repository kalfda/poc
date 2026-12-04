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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	servingv1alpha1 "github.com/kalfda/serving-operator/api/v1alpha1"
)

// TriggerReconciler reconciles a Trigger: the per-function binding
// between a running Function and a concrete source. The wiring itself
// (adapter sidecar, IRSA projection, ScaledObject) is rendered by the
// Function controller - this reconciler is validation and the
// conditions that make binding problems visible next to their cause.
type TriggerReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=kalfda.org,resources=triggers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kalfda.org,resources=triggers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kalfda.org,resources=functions;invocationmodes;credentials,verbs=get;list;watch

func (r *TriggerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var trigger servingv1alpha1.Trigger
	if err := r.Get(ctx, req.NamespacedName, &trigger); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// the wiring target is an explicit spec edge: a Function that does
	// not exist is a condition, not an operator-guessed relationship
	var fn servingv1alpha1.Function
	if err := r.Get(ctx, types.NamespacedName{Namespace: trigger.Namespace, Name: trigger.Spec.FunctionRef}, &fn); err != nil {
		if apierrors.IsNotFound(err) {
			r.setCondition(ctx, &trigger, "Ready", metav1.ConditionFalse, "FunctionNotFound",
				"function "+trigger.Spec.FunctionRef+" does not exist")
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// the invocation mode must exist (and carry an adapter for the
	// fallback - native modes are phase 2)
	var mode servingv1alpha1.InvocationMode
	if err := r.Get(ctx, types.NamespacedName{Name: trigger.Spec.InvocationMode}, &mode); err != nil {
		if apierrors.IsNotFound(err) {
			r.setCondition(ctx, &trigger, "Ready", metav1.ConditionFalse, "ModeNotFound",
				"invocation mode "+trigger.Spec.InvocationMode+" does not exist")
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// the credential admission check: a Trigger's credentialRef is only
	// valid if the credential's permittedSources covers the requested
	// source ref - the "enforcing rules about what can connect to what"
	// requirement, enforced here and nowhere else
	if ref := trigger.Spec.CredentialRef; ref != nil && ref.Name != "" {
		var cred servingv1alpha1.Credential
		if err := r.Get(ctx, types.NamespacedName{Namespace: trigger.Namespace, Name: ref.Name}, &cred); err != nil {
			if apierrors.IsNotFound(err) {
				r.setCondition(ctx, &trigger, "CredentialInvalid", metav1.ConditionTrue, "CredentialNotFound",
					"credential "+ref.Name+" does not exist")
				r.setCondition(ctx, &trigger, "Ready", metav1.ConditionFalse, "CredentialNotFound",
					"credential "+ref.Name+" does not exist")
				return ctrl.Result{}, nil
			}
			return ctrl.Result{}, err
		}
		if trigger.Spec.Source != nil && trigger.Spec.Source.Ref != "" {
			if !covers(cred.Spec.PermittedSources, trigger.Spec.Source.Ref) {
				r.setCondition(ctx, &trigger, "SourceUnauthorized", metav1.ConditionTrue, "SourceNotPermitted",
					"credential "+ref.Name+" does not permit source "+trigger.Spec.Source.Ref)
				r.setCondition(ctx, &trigger, "Ready", metav1.ConditionFalse, "SourceNotPermitted",
					"credential "+ref.Name+" does not permit source "+trigger.Spec.Source.Ref)
				return ctrl.Result{}, nil
			}
		}
		r.setCondition(ctx, &trigger, "SourceUnauthorized", metav1.ConditionFalse, "Authorized", "")
		r.setCondition(ctx, &trigger, "CredentialInvalid", metav1.ConditionFalse, "Valid", "")
	}

	r.setCondition(ctx, &trigger, "Ready", metav1.ConditionTrue, "Wired",
		"function wired to source via mode "+trigger.Spec.InvocationMode)
	log.V(1).Info("trigger validated", "function", trigger.Spec.FunctionRef, "mode", trigger.Spec.InvocationMode)
	return ctrl.Result{}, nil
}

func covers(permitted []string, source string) bool {
	for _, p := range permitted {
		if p == source || p == "*" {
			return true
		}
	}
	return false
}

func (r *TriggerReconciler) setCondition(ctx context.Context, t *servingv1alpha1.Trigger, condType string, status metav1.ConditionStatus, reason, message string) {
	if !meta.SetStatusCondition(&t.Status.Conditions, metav1.Condition{
		Type: condType, Status: status, Reason: reason, Message: message,
		ObservedGeneration: t.Generation,
	}) {
		return
	}
	if err := r.Status().Update(ctx, t); err != nil {
		logf.FromContext(ctx).Error(err, "trigger status update failed", "condition", condType)
	}
}

// SetupWithManager sets up the controller with the manager.
func (r *TriggerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&servingv1alpha1.Trigger{}).
		Complete(r)
}
