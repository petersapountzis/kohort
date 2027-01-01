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

// A run gets a UID-scoped name and selector, independent of the Agent's Service.
type policyTarget struct {
	owner  client.Object
	labels map[string]string
	egress *api.EgressSpec
}

func policyKey(owner client.Object) client.ObjectKey {
	key := client.ObjectKeyFromObject(owner)
	if _, ok := owner.(*api.AgentRun); ok {
		key.Name = "run-" + string(owner.GetUID())
	}
	return key
}

func serviceTarget(agent *api.Agent) policyTarget {
	target := policyTarget{owner: agent, labels: agentSelector(agent)}
	if agent.Spec.Security != nil {
		target.egress = agent.Spec.Security.Egress
	}
	return target
}

func (target policyTarget) networkPolicy() (*networkingv1.NetworkPolicySpec, error) {
	egress := target.egress
	if egress == nil {
		return nil, nil
	}
	spec := &networkingv1.NetworkPolicySpec{
		PodSelector: metav1.LabelSelector{MatchLabels: target.labels},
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
	return r.reconcilePolicies(ctx, serviceTarget(agent))
}

func (r *AgentReconciler) reconcilePolicies(ctx context.Context, target policyTarget) error {
	domains := target.ciliumPolicy()
	if err := r.checkEgressSupport(target.egress, domains != nil); err != nil {
		return err
	}
	// Install the native isolation policy first, even for a domain-only list.
	if err := r.reconcileNetworkPolicy(ctx, target); err != nil {
		return err
	}
	if !r.ciliumAvailable {
		return nil
	}
	return r.reconcileCiliumPolicy(ctx, target.owner, domains)
}

func (r *AgentReconciler) reconcileNetworkPolicy(ctx context.Context, target policyTarget) error {
	spec, err := target.networkPolicy()
	if err != nil {
		return err
	}
	key := policyKey(target.owner)
	policy := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
	if spec == nil {
		if err := r.Get(ctx, key, policy); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !metav1.IsControlledBy(policy, target.owner) || !policy.DeletionTimestamp.IsZero() {
			return nil
		}
		preconditions := client.Preconditions{UID: &policy.UID, ResourceVersion: &policy.ResourceVersion}
		return client.IgnoreNotFound(r.Delete(ctx, policy, preconditions))
	}

	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, policy, func() error {
		if policy.ResourceVersion != "" && !metav1.IsControlledBy(policy, target.owner) {
			return fmt.Errorf("network policy %s is not controlled by workload UID %s", key, target.owner.GetUID())
		}
		if !policy.DeletionTimestamp.IsZero() {
			return fmt.Errorf("network policy %s is deleting", key)
		}
		if err := ctrl.SetControllerReference(target.owner, policy, r.Scheme); err != nil {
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
	if !live.DeletionTimestamp.IsZero() || !metav1.IsControlledBy(live, target.owner) || !equality.Semantic.DeepEqual(live.Spec, *spec) {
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

// Avoid applying a new template while the requested security settings are unavailable.
func (r *AgentReconciler) stopAgent(ctx context.Context, agent *api.Agent) error {
	_, err := r.drainSandboxes(ctx, agent)
	return errors.Join(err, r.stopDeployment(ctx, agent))
}

func (r *AgentReconciler) stopDeployment(ctx context.Context, agent *api.Agent) error {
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

func (r *AgentReconciler) checkEgressSupport(egress *api.EgressSpec, domains bool) error {
	if domains && (!r.CiliumEnabled || !r.ciliumAvailable) {
		return errors.New("domain rules require --cilium-enabled and the CiliumNetworkPolicy API")
	}
	if egress != nil && egress.Mode != api.EgressAllowAll && !r.NetworkPolicyEnabled {
		return errors.New("NetworkPolicy enforcement has not been confirmed by the cluster operator")
	}
	return nil
}
