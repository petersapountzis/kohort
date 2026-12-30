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

func setAgentStatus(a *api.Agent, d *appsv1.Deployment, svc *corev1.Service, deploymentErr, serviceErr error) {
	status := &a.Status
	status.ObservedGeneration = a.Generation
	status.ReadyReplicas = nil
	desired := ptr.Deref(a.Spec.Replicas, 1)
	set := func(kind string, value metav1.ConditionStatus, reason, message string) {
		meta.SetStatusCondition(&status.Conditions, metav1.Condition{
			Type: kind, Status: value, Reason: reason, Message: message, ObservedGeneration: a.Generation,
		})
	}
	if deploymentErr != nil {
		reason := "DeploymentReconcileFailed"
		if errors.Is(deploymentErr, errProfileUnavailable) {
			reason = "SecurityProfileUnavailable"
		} else if errors.Is(deploymentErr, errEgressBlocked) {
			reason = "EgressBlocked"
		} else if apierrors.HasStatusCause(deploymentErr, metav1.CauseTypeFieldManagerConflict) {
			reason = "DeploymentFieldConflict"
		}
		set(api.ConditionDeploymentReady, metav1.ConditionFalse, reason, deploymentErr.Error())
		set(api.ConditionServiceReady, metav1.ConditionUnknown, "NotChecked", "Service reconciliation was skipped")
		set(api.ConditionAvailable, metav1.ConditionUnknown, "AvailabilityUnknown", "Deployment could not be verified")
		set(api.ConditionReady, metav1.ConditionFalse, reason, deploymentErr.Error())
		return
	}

	status.ReadyReplicas = new(d.Status.ReadyReplicas)
	complete := rolloutComplete(d, desired)
	if complete {
		set(api.ConditionDeploymentReady, metav1.ConditionTrue, "RolloutComplete", "Deployment matches the requested generation and scale")
	} else {
		set(api.ConditionDeploymentReady, metav1.ConditionFalse, "RolloutProgressing",
			fmt.Sprintf("%d updated, %d ready, %d available, %d desired", d.Status.UpdatedReplicas, d.Status.ReadyReplicas, d.Status.AvailableReplicas, desired))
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
	case d.DeletionTimestamp.IsZero() && d.Status.AvailableReplicas >= desired:
		set(api.ConditionAvailable, metav1.ConditionTrue, "ReplicasAvailable", "Requested capacity is available")
	default:
		set(api.ConditionAvailable, metav1.ConditionFalse, "InsufficientReplicas", "Waiting for available replicas")
	}
	switch {
	case !complete:
		set(api.ConditionReady, metav1.ConditionFalse, "RolloutProgressing", "Waiting for the latest Deployment rollout")
	case desired == 0:
		set(api.ConditionReady, metav1.ConditionTrue, "ScaledToZero", "Deployment has scaled to zero")
	default:
		set(api.ConditionReady, metav1.ConditionTrue, "AgentReady", "Rollout complete and Service configured")
	}
}
