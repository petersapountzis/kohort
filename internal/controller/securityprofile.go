package controller

import (
	"context"
	"errors"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

const profileIndex = "spec.securityProfileRef.name"

var errProfileUnavailable = errors.New("security profile unavailable")

// Resolve onto a copy so the stored Agent always retains its reference.
func (r *AgentReconciler) resolveSecurity(ctx context.Context, agent *api.Agent) (*api.Agent, error) {
	ref := agent.Spec.SecurityProfileRef
	if ref == nil {
		return agent, nil
	}
	key := client.ObjectKey{Namespace: agent.Namespace, Name: ref.Name}
	profile := &api.SecurityProfile{}
	if err := r.APIReader.Get(ctx, key, profile); err != nil {
		return nil, fmt.Errorf("read SecurityProfile %s: %w", key, err)
	}
	if !profile.DeletionTimestamp.IsZero() {
		return nil, fmt.Errorf("SecurityProfile %s is deleting", key)
	}

	effective := agent.DeepCopy()
	effective.Spec.SecurityProfileRef = nil
	effective.Spec.Security = &profile.Spec
	return effective, nil
}

func indexProfileReference(obj client.Object) []string {
	ref := obj.(*api.Agent).Spec.SecurityProfileRef
	if ref == nil {
		return nil
	}
	return []string{ref.Name}
}

func (r *AgentReconciler) agentsForProfile(ctx context.Context, profile client.Object) []reconcile.Request {
	return r.matchingAgents(ctx, client.MatchingFields{profileIndex: profile.GetName()}, client.InNamespace(profile.GetNamespace()))
}

func (r *AgentReconciler) matchingAgents(ctx context.Context, match client.MatchingFields, scope ...client.ListOption) []reconcile.Request {
	var agents api.AgentList
	if err := r.List(ctx, &agents, append(scope, match)...); err != nil {
		logf.FromContext(ctx).Error(err, "Could not list Agents for referenced resource", "fields", match)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(agents.Items))
	for i := range agents.Items {
		key := client.ObjectKeyFromObject(&agents.Items[i])
		requests = append(requests, reconcile.Request{NamespacedName: key})
	}
	return requests
}
