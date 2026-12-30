package controller

import (
	"context"
	"errors"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

var errEgressBlocked = errors.New("cannot configure requested egress")

func networkPolicyForAgent(agent *api.Agent) (*networkingv1.NetworkPolicySpec, error) {
	if agent.Spec.Security == nil || agent.Spec.Security.Egress == nil {
		return nil, nil
	}
	egress := agent.Spec.Security.Egress
	spec := &networkingv1.NetworkPolicySpec{
		PodSelector: metav1.LabelSelector{MatchLabels: agentSelector(agent)},
		PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
	}
	switch egress.Mode {
	case api.EgressAllowAll:
		return nil, nil
	case api.EgressDenyAll:
		// Selecting egress with no rules allows no outbound connections from this policy.
		return spec, nil
	case api.EgressAllowList:
		for _, rule := range egress.Allow {
			if rule.Domain != "" {
				continue
			}
			peer := networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: rule.CIDR}}
			port := networkingv1.NetworkPolicyPort{
				Protocol: new(corev1.ProtocolTCP),
				Port:     new(intstr.FromInt32(rule.Port)),
			}
			// Separate rules prevent pairing a destination with another destination's port.
			spec.Egress = append(spec.Egress, networkingv1.NetworkPolicyEgressRule{
				To:    []networkingv1.NetworkPolicyPeer{peer},
				Ports: []networkingv1.NetworkPolicyPort{port},
			})
		}
		return spec, nil
	default:
		return nil, fmt.Errorf("unsupported egress mode %q", egress.Mode)
	}
}

func (r *AgentReconciler) reconcileEgress(ctx context.Context, agent *api.Agent) error {
	domains := ciliumPolicyForAgent(agent)
	if domains != nil && (!r.CiliumEnabled || !r.ciliumAvailable) {
		return errors.New("domain rules require --cilium-enabled and the CiliumNetworkPolicy API")
	}
	// Install the native isolation policy first, even for a domain-only list.
	if err := r.reconcileNetworkPolicy(ctx, agent); err != nil {
		return err
	}
	if !r.ciliumAvailable {
		return nil
	}
	return r.reconcileCiliumPolicy(ctx, agent, domains)
}

func (r *AgentReconciler) reconcileNetworkPolicy(ctx context.Context, agent *api.Agent) error {
	spec, err := networkPolicyForAgent(agent)
	if err != nil {
		return err
	}
	key := client.ObjectKeyFromObject(agent)
	policy := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
	if spec == nil {
		if err := r.Get(ctx, key, policy); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !metav1.IsControlledBy(policy, agent) || !policy.DeletionTimestamp.IsZero() {
			return nil
		}
		preconditions := client.Preconditions{UID: &policy.UID, ResourceVersion: &policy.ResourceVersion}
		return client.IgnoreNotFound(r.Delete(ctx, policy, preconditions))
	}
	if !r.NetworkPolicyEnabled {
		return errors.New("NetworkPolicy enforcement has not been confirmed by the cluster operator")
	}

	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, policy, func() error {
		if policy.ResourceVersion != "" && !metav1.IsControlledBy(policy, agent) {
			return fmt.Errorf("network policy %s is not controlled by Agent UID %s", key, agent.UID)
		}
		if !policy.DeletionTimestamp.IsZero() {
			return fmt.Errorf("network policy %s is deleting", key)
		}
		if err := ctrl.SetControllerReference(agent, policy, r.Scheme); err != nil {
			return err
		}
		policy.Spec = *spec
		return nil
	})
	if err != nil {
		return err
	}
	// Verify the admitted policy directly, even when the cache reported no change.
	live := &networkingv1.NetworkPolicy{}
	if err := r.APIReader.Get(ctx, key, live); err != nil {
		return err
	}
	if !live.DeletionTimestamp.IsZero() || !metav1.IsControlledBy(live, agent) || !equality.Semantic.DeepEqual(live.Spec, *spec) {
		return fmt.Errorf("network policy %s does not match requested egress", key)
	}
	return nil
}

func (r *AgentReconciler) stopIfRestricted(ctx context.Context, agent *api.Agent) error {
	if agent.Spec.Security == nil || agent.Spec.Security.Egress == nil || agent.Spec.Security.Egress.Mode == api.EgressAllowAll {
		// Failure to remove an old restriction does not warrant stopping an unrestricted workload.
		return nil
	}
	return r.stopAgent(ctx, agent)
}

// stopAgent only changes scale. Applying a new template here could start an unprotected rollout.
func (r *AgentReconciler) stopAgent(ctx context.Context, agent *api.Agent) error {
	d := &appsv1.Deployment{}
	key := client.ObjectKeyFromObject(agent)
	if err := r.APIReader.Get(ctx, key, d); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(d, agent) || (d.Spec.Replicas != nil && *d.Spec.Replicas == 0) {
		return nil
	}
	patch := client.MergeFromWithOptions(d.DeepCopy(), client.MergeFromWithOptimisticLock{})
	d.Spec.Replicas = new(int32(0))
	return r.Patch(ctx, d, patch, client.FieldOwner(workloadManager))
}
