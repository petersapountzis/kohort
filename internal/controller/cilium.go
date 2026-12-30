package controller

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	slim "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	"github.com/cilium/cilium/pkg/labels"
	policy "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

// ciliumPolicyForAgent adds DNS and domain permissions alongside the native
// NetworkPolicy. CIDR rules stay in the native policy, including for mixed lists.
func ciliumPolicyForAgent(agent *api.Agent) *ciliumv2.CiliumNetworkPolicy {
	if agent.Spec.Security == nil || agent.Spec.Security.Egress == nil {
		return nil
	}
	egress := agent.Spec.Security.Egress
	if egress.Mode != api.EgressAllowList {
		return nil
	}

	seen := sets.New[string]()
	var names policy.PortRulesDNS
	var rules []policy.EgressRule
	for _, rule := range egress.Allow {
		if rule.Domain == "" {
			continue
		}
		if !seen.Has(rule.Domain) {
			seen.Insert(rule.Domain)
			names = append(names, policy.PortRuleDNS{MatchName: rule.Domain})
		}
		rules = append(rules, domainRule(rule))
	}
	if len(names) == 0 {
		return nil
	}
	rules = append(rules, dnsRule(names))

	return &ciliumv2.CiliumNetworkPolicy{
		TypeMeta:   metav1.TypeMeta{APIVersion: ciliumv2.SchemeGroupVersion.String(), Kind: ciliumv2.CNPKindDefinition},
		ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace},
		Spec:       &policy.Rule{EndpointSelector: podSelector(agentSelector(agent)), Egress: rules},
	}
}

func podSelector(match map[string]string) policy.EndpointSelector {
	// Cilium's constructor fills a private cache that DeepEqual compares
	// but the API server never stores. Build the persisted fields directly.
	keys := make(map[string]string, len(match))
	for key, value := range match {
		keys[labels.LabelSourceK8sKeyPrefix+key] = value
	}
	return policy.EndpointSelector{LabelSelector: &slim.LabelSelector{MatchLabels: keys}}
}

func domainRule(rule api.EgressRule) policy.EgressRule {
	port := policy.PortProtocol{Protocol: policy.ProtoTCP, Port: strconv.Itoa(int(rule.Port))}
	transport := policy.PortRule{Ports: []policy.PortProtocol{port}}
	if ptr.Deref(rule.TLS, true) {
		transport.ServerNames = []policy.ServerName{policy.ServerName(rule.Domain)}
	}
	return policy.EgressRule{
		ToFQDNs: policy.FQDNSelectorSlice{{MatchName: rule.Domain}},
		ToPorts: policy.PortRules{transport},
	}
}

// Generate a separate rule allowing DNS queries to CoreDNS over TCP and UDP port 53, restricted to the declared names.
func dnsRule(names policy.PortRulesDNS) policy.EgressRule {
	resolver := podSelector(map[string]string{
		"io.kubernetes.pod.namespace": "kube-system",
		"k8s-app":                     "kube-dns",
	})
	transport := policy.PortRule{
		Ports: []policy.PortProtocol{
			{Protocol: policy.ProtoUDP, Port: "53"},
			{Protocol: policy.ProtoTCP, Port: "53"},
		},
		Rules: &policy.L7Rules{DNS: names},
	}
	return policy.EgressRule{
		EgressCommonRule: policy.EgressCommonRule{ToEndpoints: []policy.EndpointSelector{resolver}},
		ToPorts:          policy.PortRules{transport},
	}
}

func (r *AgentReconciler) reconcileCiliumPolicy(ctx context.Context, agent *api.Agent, desired *ciliumv2.CiliumNetworkPolicy) error {
	key := client.ObjectKeyFromObject(agent)
	live := &ciliumv2.CiliumNetworkPolicy{}
	err := r.APIReader.Get(ctx, key, live)
	if apierrors.IsNotFound(err) {
		if desired == nil {
			return nil
		}
		if err := ctrl.SetControllerReference(agent, desired, r.Scheme); err != nil {
			return err
		}
		if err := r.Create(ctx, desired); err != nil {
			return err
		}
		return errCiliumPending
	}
	if err != nil {
		return err
	}
	if !metav1.IsControlledBy(live, agent) {
		if desired == nil {
			return nil
		}
		return fmt.Errorf("CiliumNetworkPolicy %s is not controlled by Agent UID %s", key, agent.UID)
	}
	if !live.DeletionTimestamp.IsZero() {
		return errCiliumPending
	}
	// Valid has no observedGeneration. Replace changed policies so an old
	// condition cannot authorize a new set of destinations. Reject extra specs.
	if desired == nil || len(live.Specs) != 0 || !live.Spec.DeepEqual(desired.Spec) {
		preconditions := client.Preconditions{UID: &live.UID, ResourceVersion: &live.ResourceVersion}
		if err := r.Delete(ctx, live, preconditions); client.IgnoreNotFound(err) != nil {
			return err
		}
		return errCiliumPending
	}
	return checkCiliumValidation(live)
}

var errCiliumPending = errors.New("waiting for Cilium policy reconciliation")

func checkCiliumValidation(live *ciliumv2.CiliumNetworkPolicy) error {
	for _, condition := range live.Status.Conditions {
		if condition.Type != ciliumv2.PolicyConditionValid {
			continue
		}
		switch condition.Status {
		case corev1.ConditionTrue:
			return nil
		case corev1.ConditionFalse:
			return fmt.Errorf("policy rejected by Cilium: %s", condition.Message)
		}
	}
	return errCiliumPending
}
