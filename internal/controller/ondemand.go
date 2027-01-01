package controller

import (
	"context"
	"errors"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
	"github.com/petersapountzis/kohort/internal/parameters"
)

// Delete only the version whose controller reference we verified, and keep
// the owner visible until Kubernetes has drained its dependent Pods.
func (r *AgentReconciler) deleteForeground(ctx context.Context, child client.Object) error {
	uid, version := child.GetUID(), child.GetResourceVersion()
	guard := client.Preconditions{UID: &uid, ResourceVersion: &version}
	return client.IgnoreNotFound(r.Delete(ctx, child, guard, client.PropagationPolicy(metav1.DeletePropagationForeground)))
}

func (r *AgentReconciler) drainChild(ctx context.Context, agent *api.Agent, child client.Object) (bool, error) {
	if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(agent), child); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(child, agent) {
		return false, nil
	}
	if child.GetDeletionTimestamp() != nil {
		return true, nil
	}
	return true, r.deleteForeground(ctx, child)
}

// Switching modes drains the Service workload before removing its egress policies.
// A namesake owned by another controller must never be deleted.
func (r *AgentReconciler) drainService(ctx context.Context, agent *api.Agent) (bool, error) {
	waiting, err := r.drainSandboxes(ctx, agent)
	if err != nil {
		return false, err
	}
	for _, child := range []client.Object{&corev1.Service{}, &appsv1.Deployment{}} {
		draining, err := r.drainChild(ctx, agent, child)
		if err != nil {
			return false, err
		}
		waiting = waiting || draining
	}
	if waiting {
		return true, nil
	}
	return false, r.reconcilePolicies(ctx, policyTarget{owner: agent})
}

func (r *AgentReconciler) resolveRunTemplate(ctx context.Context, agent *api.Agent) (*api.Agent, error) {
	effective, err := r.resolveSecurity(ctx, agent)
	if err != nil {
		return nil, err
	}
	if err := parameters.Validate(&effective.Spec); err != nil {
		return nil, err
	}
	if err := validateMounts(effective); err != nil {
		return nil, err
	}
	if effective.Spec.Sandbox != nil {
		if err := r.checkSandbox(ctx, effective.Spec.Sandbox); err != nil {
			return nil, err
		}
	}
	target := serviceTarget(effective)
	if err := r.checkEgressSupport(target.egress, target.ciliumPolicy() != nil); err != nil {
		return nil, err
	}
	return effective, nil
}

func (r *AgentReconciler) registerOnDemand(ctx context.Context, agent *api.Agent) (ctrl.Result, error) {
	before := agent.Status.DeepCopy()
	waiting, err := r.drainService(ctx, agent)
	if !waiting && err == nil {
		_, err = r.resolveRunTemplate(ctx, agent)
	}
	ready, reason, message := metav1.ConditionTrue, "Registered", "Ready to accept AgentRuns"
	result := ctrl.Result{}
	if err != nil {
		ready, reason, message = metav1.ConditionFalse, "RegistrationBlocked", err.Error()
	} else if waiting {
		ready, reason, message = metav1.ConditionFalse, "DrainingService", "Waiting for Service resources to be removed"
		result.RequeueAfter = time.Second
	}
	agent.Status.ObservedGeneration = agent.Generation
	agent.Status.ReadyReplicas = nil
	conditions := &agent.Status.Conditions
	meta.RemoveStatusCondition(conditions, api.ConditionDeploymentReady)
	meta.RemoveStatusCondition(conditions, api.ConditionSandboxReady)
	meta.RemoveStatusCondition(conditions, api.ConditionServiceReady)
	for _, kind := range []string{api.ConditionReady, api.ConditionAvailable} {
		meta.SetStatusCondition(conditions, metav1.Condition{
			Type: kind, Status: ready, Reason: reason, Message: message, ObservedGeneration: agent.Generation,
		})
	}
	if !equality.Semantic.DeepEqual(*before, agent.Status) {
		err = errors.Join(err, r.Status().Update(ctx, agent))
	}
	return result, err
}
