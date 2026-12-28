package controller

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	agentsv1alpha1 "github.com/petersapountzis/kohort/api/v1alpha1"
)

// AgentReconciler reconciles an Agent and its Deployment.
type AgentReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agents,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agents/finalizers,verbs=update

// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update

// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update

// Reconcile maintains the workload and network endpoint for an active Agent.
func (r *AgentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var agent agentsv1alpha1.Agent
	if err := r.Get(ctx, req.NamespacedName, &agent); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !agent.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	replicas := ptr.Deref(agent.Spec.Replicas, 1)
	log.Info("Reconciling Agent",
		"image", agent.Spec.Runtime.Image,
		"desiredReplicas", replicas,
		"generation", agent.Generation,
	)

	if err := r.reconcileDeployment(ctx, &agent); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, r.reconcileService(ctx, &agent)
}

// SetupWithManager sets up the controller with the Manager.
func (r *AgentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentsv1alpha1.Agent{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Named("agent").
		Complete(r)
}
