package controller

import (
	"errors"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

// rolloutComplete mirrors Deployment completion, including a desired scale of zero.
// Terminating Pods have already left the active replica counts.
func rolloutComplete(d *appsv1.Deployment, desired int32) bool {
	s := d.Status
	return d.DeletionTimestamp.IsZero() &&
		s.ObservedGeneration == d.Generation &&
		ptr.Deref(d.Spec.Replicas, 1) == desired &&
		s.Replicas == desired && s.UpdatedReplicas == desired &&
		s.ReadyReplicas == desired && s.AvailableReplicas == desired
}

// serviceWorkload separates the backend's observation from the Service and
// aggregate conditions common to every long-running Agent.
type serviceWorkload struct {
	ready, available int32
	complete         bool
	draining         bool
	message          string
}

func deploymentState(d *appsv1.Deployment, desired int32) serviceWorkload {
	state := serviceWorkload{
		ready: d.Status.ReadyReplicas, complete: rolloutComplete(d, desired),
		message: fmt.Sprintf("%d updated, %d ready, %d available, %d desired",
			d.Status.UpdatedReplicas, d.Status.ReadyReplicas, d.Status.AvailableReplicas, desired),
	}
	if d.DeletionTimestamp.IsZero() {
		state.available = d.Status.AvailableReplicas
	}
	return state
}

func setAgentStatus(a *api.Agent, workload serviceWorkload, svc *corev1.Service, workloadErr, serviceErr error) {
	kind, condition, oldCondition := "Deployment", api.ConditionDeploymentReady, api.ConditionSandboxReady
	if a.Spec.Sandbox != nil {
		kind, condition, oldCondition = "Sandbox", api.ConditionSandboxReady, api.ConditionDeploymentReady
	}
	meta.RemoveStatusCondition(&a.Status.Conditions, oldCondition)
	status := &a.Status
	status.ObservedGeneration = a.Generation
	status.ReadyReplicas = nil
	desired := ptr.Deref(a.Spec.Replicas, 1)
	set := func(kind string, value metav1.ConditionStatus, reason, message string) {
		meta.SetStatusCondition(&status.Conditions, metav1.Condition{
			Type: kind, Status: value, Reason: reason, Message: message, ObservedGeneration: a.Generation,
		})
	}
	if workloadErr != nil {
		reason := kind + "ReconcileFailed"
		if errors.Is(workloadErr, errProfileUnavailable) {
			reason = "SecurityProfileUnavailable"
		} else if errors.Is(workloadErr, errEgressBlocked) {
			reason = "EgressBlocked"
		} else if errors.Is(workloadErr, errSandboxUnavailable) {
			reason = "SandboxUnavailable"
		} else if apierrors.HasStatusCause(workloadErr, metav1.CauseTypeFieldManagerConflict) {
			reason = "DeploymentFieldConflict"
		}
		set(condition, metav1.ConditionFalse, reason, workloadErr.Error())
		set(api.ConditionServiceReady, metav1.ConditionUnknown, "NotChecked", "Service reconciliation was skipped")
		if errors.Is(workloadErr, errSandboxUnavailable) {
			set(api.ConditionAvailable, metav1.ConditionFalse, reason, "The requested sandbox cannot be provided")
		} else {
			set(api.ConditionAvailable, metav1.ConditionUnknown, "AvailabilityUnknown", kind+" could not be verified")
		}
		set(api.ConditionReady, metav1.ConditionFalse, reason, workloadErr.Error())
		return
	}

	status.ReadyReplicas = new(workload.ready)
	if workload.complete {
		set(condition, metav1.ConditionTrue, "RolloutComplete", kind+" matches the requested generation and scale")
	} else {
		set(condition, metav1.ConditionFalse, "RolloutProgressing", workload.message)
	}

	if serviceErr != nil {
		set(api.ConditionServiceReady, metav1.ConditionFalse, "ServiceReconcileFailed", serviceErr.Error())
	} else if !svc.DeletionTimestamp.IsZero() || svc.Spec.ClusterIP == "" || svc.Spec.ClusterIP == corev1.ClusterIPNone {
		set(api.ConditionServiceReady, metav1.ConditionFalse, "ServicePending", "Waiting for a ClusterIP Service")
	} else {
		set(api.ConditionServiceReady, metav1.ConditionTrue, "ServiceConfigured", "HTTP Service is configured")
	}
	if !meta.IsStatusConditionTrue(status.Conditions, api.ConditionServiceReady) {
		set(api.ConditionAvailable, metav1.ConditionFalse, "ServiceUnavailable", "Service is not configured")
		set(api.ConditionReady, metav1.ConditionFalse, "ServiceUnavailable", "Service is not configured")
		return
	}

	switch {
	case desired == 0:
		set(api.ConditionAvailable, metav1.ConditionFalse, "ZeroDesiredReplicas", "No replicas requested")
	case workload.available >= desired:
		set(api.ConditionAvailable, metav1.ConditionTrue, "ReplicasAvailable", "Requested capacity is available")
	default:
		set(api.ConditionAvailable, metav1.ConditionFalse, "InsufficientReplicas", "Waiting for available replicas")
	}
	switch {
	case !workload.complete:
		set(api.ConditionReady, metav1.ConditionFalse, "RolloutProgressing", "Waiting for the latest "+kind+" rollout")
	case desired == 0:
		set(api.ConditionReady, metav1.ConditionTrue, "ScaledToZero", kind+" has scaled to zero")
	default:
		set(api.ConditionReady, metav1.ConditionTrue, "AgentReady", "Rollout complete and Service configured")
	}
}
