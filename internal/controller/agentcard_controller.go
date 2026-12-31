package controller

import (
	"context"
	"fmt"
	"maps"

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
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

const cardAgentIndex = "spec.agentRef.name"

// AgentCardReconciler resolves static cards against their referenced workloads.
type AgentCardReconciler struct {
	client.Client
}

// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agentcards,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agentcards/status,verbs=get;update
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agents,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch

// Reconcile updates only the card's status. The author owns the advertised skills.
func (r *AgentCardReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var card api.AgentCard
	if err := r.Get(ctx, req.NamespacedName, &card); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !card.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	before := card.Status.DeepCopy()
	if err := r.resolveCard(ctx, &card); err != nil {
		return ctrl.Result{}, err
	}
	if equality.Semantic.DeepEqual(*before, card.Status) {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, r.Status().Update(ctx, &card)
}

func (r *AgentCardReconciler) resolveCard(ctx context.Context, card *api.AgentCard) error {
	// Drop old URLs when a reference changes or the backing Service disappears.
	card.Status.SupportedInterfaces = nil
	setAvailable := func(status metav1.ConditionStatus, reason, message string) {
		meta.SetStatusCondition(&card.Status.Conditions, metav1.Condition{
			Type: api.ConditionAvailable, Status: status, Reason: reason, Message: message,
			ObservedGeneration: card.Generation,
		})
	}

	key := client.ObjectKey{Namespace: card.Namespace, Name: card.Spec.AgentRef.Name}
	var agent api.Agent
	if err := r.Get(ctx, key, &agent); apierrors.IsNotFound(err) {
		setAvailable(metav1.ConditionFalse, "AgentNotFound", "Referenced Agent does not exist")
		return nil
	} else if err != nil {
		return err
	}
	if !agent.DeletionTimestamp.IsZero() {
		setAvailable(metav1.ConditionFalse, "AgentDeleting", "Referenced Agent is being deleted")
		return nil
	}

	// Kohort gives an Agent and its Service the same namespace and name.
	var service corev1.Service
	if err := r.Get(ctx, key, &service); apierrors.IsNotFound(err) {
		setAvailable(metav1.ConditionFalse, "ServiceNotFound", "Waiting for the Agent's Service")
		return nil
	} else if err != nil {
		return err
	}
	if !matchesAgentService(&agent, &service) {
		setAvailable(metav1.ConditionFalse, "ServiceUnavailable", "Waiting for the Agent's managed HTTP Service")
		return nil
	}

	// The Service address survives scale-to-zero. Availability is a separate signal.
	baseURL := fmt.Sprintf("http://%s.%s.svc.cluster.local", service.Name, service.Namespace)
	for _, declared := range card.Spec.SupportedInterfaces {
		endpoint := a2a.AgentInterface{
			URL:             baseURL + declared.Path,
			ProtocolBinding: declared.ProtocolBinding,
			ProtocolVersion: declared.ProtocolVersion,
		}
		card.Status.SupportedInterfaces = append(card.Status.SupportedInterfaces, endpoint)
	}

	available := meta.FindStatusCondition(agent.Status.Conditions, api.ConditionAvailable)
	if available == nil || available.ObservedGeneration != agent.Generation {
		setAvailable(metav1.ConditionUnknown, "AgentStatusPending", "Waiting for the current Agent generation")
		return nil
	}
	setAvailable(available.Status, available.Reason, available.Message)
	return nil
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
	return port.Name == httpPortName && port.Protocol == corev1.ProtocolTCP &&
		port.Port == 80 && port.TargetPort == intstr.FromString(httpPortName)
}

// SetupWithManager watches both dependencies, including changes to Agent status.
func (r *AgentCardReconciler) SetupWithManager(mgr ctrl.Manager) error {
	indexer := mgr.GetFieldIndexer()
	indexAgent := func(obj client.Object) []string {
		return []string{obj.(*api.AgentCard).Spec.AgentRef.Name}
	}
	if err := indexer.IndexField(context.Background(), &api.AgentCard{}, cardAgentIndex, indexAgent); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&api.AgentCard{}).
		Watches(&api.Agent{}, handler.EnqueueRequestsFromMapFunc(r.cardsForAgent)).
		Watches(&corev1.Service{}, handler.EnqueueRequestsFromMapFunc(r.cardsForAgent)).
		Named("agentcard").
		Complete(r)
}

func (r *AgentCardReconciler) cardsForAgent(ctx context.Context, obj client.Object) []ctrl.Request {
	var cards api.AgentCardList
	namespace := client.InNamespace(obj.GetNamespace())
	match := client.MatchingFields{cardAgentIndex: obj.GetName()}
	if err := r.List(ctx, &cards, namespace, match); err != nil {
		logf.FromContext(ctx).Error(err, "Could not list AgentCards", "agent", client.ObjectKeyFromObject(obj))
		return nil
	}

	requests := make([]ctrl.Request, 0, len(cards.Items))
	for i := range cards.Items {
		key := client.ObjectKeyFromObject(&cards.Items[i])
		requests = append(requests, ctrl.Request{NamespacedName: key})
	}
	return requests
}
