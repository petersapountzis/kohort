package controller

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

const cardSourceKey = "agents.kohort.dev/card-source"

// AgentCardReconciler publishes one public contract per opted-in Agent.
type AgentCardReconciler struct {
	client.Client
	fetch func(context.Context, *corev1.Service) (*api.CardDefinition, error)
}

// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agentcards,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agentcards/status,verbs=get;update
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agents,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch

func (r *AgentCardReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	key := req.NamespacedName
	var agent api.Agent
	if err := r.Get(ctx, key, &agent); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !agent.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	var card api.AgentCard
	err := r.Get(ctx, key, &card)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	exists := err == nil
	if exists && !card.DeletionTimestamp.IsZero() {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	discovery := agent.Spec.Discovery
	if exists && !metav1.IsControlledBy(&card, &agent) {
		if discovery == nil {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("AgentCard %s already exists outside this Agent's ownership", key)
	}
	if discovery == nil || (exists && discovery.Protocol == "A2A" && card.Annotations[cardSourceKey] != discovery.Protocol) {
		// Never present static skills as if they came from a runtime.
		if !exists {
			return ctrl.Result{}, nil
		}
		guard := client.Preconditions{UID: &card.UID, ResourceVersion: &card.ResourceVersion}
		return ctrl.Result{}, client.IgnoreNotFound(r.Delete(ctx, &card, guard))
	}

	service, err := r.cardService(ctx, &agent)
	if err != nil {
		return ctrl.Result{}, err
	}
	definition := discovery.Static
	result := ctrl.Result{}
	var fetchErr error
	if discovery.Protocol == "A2A" {
		result.RequeueAfter = 5 * time.Minute
		if service != nil && currentAvailability(&agent) == metav1.ConditionTrue {
			fetch := r.fetch
			if fetch == nil {
				fetch = fetchAgentCard
			}
			definition, fetchErr = fetch(ctx, service)
		}
		// Preserve the last known skills while paused. Never invent a card
		// from a missing or invalid first response.
		if definition == nil && !exists {
			if fetchErr != nil {
				return ctrl.Result{}, fetchErr
			}
			return result, nil
		}
	}
	if definition != nil {
		desired := api.AgentCardSpec{
			AgentRef:       api.AgentReference{Name: agent.Name},
			Parameters:     agent.Spec.Parameters,
			CardDefinition: *definition,
		}
		if err := r.publishCard(ctx, &agent, &card, desired); err != nil {
			return ctrl.Result{}, err
		}
	}

	before := card.Status.DeepCopy()
	setCardStatus(&card, &agent, service, fetchErr)
	if !equality.Semantic.DeepEqual(*before, card.Status) {
		if err := r.Status().Update(ctx, &card); err != nil {
			return ctrl.Result{}, err
		}
	}
	if fetchErr != nil {
		return ctrl.Result{}, fetchErr
	}
	return result, nil
}

func (r *AgentCardReconciler) publishCard(ctx context.Context, agent *api.Agent, card *api.AgentCard, desired api.AgentCardSpec) error {
	source := agent.Spec.Discovery.Protocol
	if source == "" {
		source = "static"
	}
	if card.Annotations == nil {
		card.Annotations = make(map[string]string)
	}
	sourceChanged := card.Annotations[cardSourceKey] != source
	card.Annotations[cardSourceKey] = source
	if card.ResourceVersion == "" {
		card.Name, card.Namespace = agent.Name, agent.Namespace
		card.Spec = desired
		if err := ctrl.SetControllerReference(agent, card, r.Scheme()); err != nil {
			return err
		}
		return r.Create(ctx, card)
	}
	if !sourceChanged && equality.Semantic.DeepEqual(card.Spec, desired) {
		return nil
	}
	card.Spec = desired
	return r.Update(ctx, card)
}

func (r *AgentCardReconciler) cardService(ctx context.Context, agent *api.Agent) (*corev1.Service, error) {
	if agent.Spec.Execution.Mode == api.ExecutionOnDemand {
		return nil, nil
	}
	var service corev1.Service
	if err := r.Get(ctx, client.ObjectKeyFromObject(agent), &service); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if !matchesAgentService(agent, &service) {
		return nil, nil
	}
	return &service, nil
}

func currentAvailability(agent *api.Agent) metav1.ConditionStatus {
	c := meta.FindStatusCondition(agent.Status.Conditions, api.ConditionAvailable)
	if c == nil || c.ObservedGeneration != agent.Generation {
		return metav1.ConditionUnknown
	}
	return c.Status
}

func setCardStatus(card *api.AgentCard, agent *api.Agent, service *corev1.Service, fetchErr error) {
	card.Status.ExecutionMode = agent.Spec.Execution.Mode
	card.Status.SupportedInterfaces = nil
	if service != nil {
		for _, declared := range card.Spec.SupportedInterfaces {
			card.Status.SupportedInterfaces = append(card.Status.SupportedInterfaces, a2a.AgentInterface{
				URL: serviceURL(service) + declared.Path, ProtocolBinding: declared.ProtocolBinding, ProtocolVersion: declared.ProtocolVersion,
			})
		}
	}
	condition := metav1.Condition{Type: api.ConditionAvailable, ObservedGeneration: card.Generation, Status: metav1.ConditionFalse}
	switch {
	case service == nil && agent.Spec.Execution.Mode != api.ExecutionOnDemand:
		condition.Reason, condition.Message = "ServiceUnavailable", "Waiting for a managed Service"
	case fetchErr != nil:
		condition.Reason, condition.Message = "DiscoveryFailed", "Could not refresh the last known AgentCard"
	case currentAvailability(agent) == metav1.ConditionUnknown:
		condition.Status = metav1.ConditionUnknown
		condition.Reason, condition.Message = "AgentStatusPending", "Waiting for the current Agent generation"
	default:
		c := meta.FindStatusCondition(agent.Status.Conditions, api.ConditionAvailable)
		condition.Status, condition.Reason = c.Status, c.Reason
		condition.Message = "Agent availability is " + string(c.Status)
	}
	meta.SetStatusCondition(&card.Status.Conditions, condition)
}

func serviceURL(service *corev1.Service) string {
	return fmt.Sprintf("http://%s.%s.svc.cluster.local", service.Name, service.Namespace)
}

func matchesAgentService(agent *api.Agent, service *corev1.Service) bool {
	if !metav1.IsControlledBy(service, agent) || !service.DeletionTimestamp.IsZero() {
		return false
	}
	spec := service.Spec
	if spec.Type != corev1.ServiceTypeClusterIP || spec.ClusterIP == "" || spec.ClusterIP == corev1.ClusterIPNone {
		return false
	}
	if !maps.Equal(spec.Selector, agentSelector(agent)) || len(spec.Ports) != 1 {
		return false
	}
	port := spec.Ports[0]
	return port.Name == httpPortName && port.Protocol == corev1.ProtocolTCP && port.Port == 80 && port.TargetPort == intstr.FromString(httpPortName)
}

// All three objects have the same key. Watching card deletion also repairs drift.
func (r *AgentCardReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&api.Agent{}).
		Watches(&api.AgentCard{}, &handler.EnqueueRequestForObject{}).
		Watches(&corev1.Service{}, &handler.EnqueueRequestForObject{}).
		Named("agentcard").Complete(r)
}
