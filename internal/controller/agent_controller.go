package controller

import (
	"context"
	"errors"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	agentsv1alpha1 "github.com/petersapountzis/kohort/api/v1alpha1"
)

// AgentReconciler reconciles an Agent and its owned workload and Service.
type AgentReconciler struct {
	client.Client
	Scheme               *runtime.Scheme
	NetworkPolicyEnabled bool
	CiliumEnabled        bool
	ciliumAvailable      bool
	APIReader            client.Reader
}

// +kubebuilder:rbac:groups=agents.kohort.dev,resources=securityprofiles,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agents,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agents/status,verbs=get;update
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agents/finalizers,verbs=update

// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete

// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;delete

// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;delete

// +kubebuilder:rbac:groups=cilium.io,resources=ciliumnetworkpolicies,verbs=get;list;watch;create;delete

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

	if agent.Spec.Execution.Mode == agentsv1alpha1.ExecutionOnDemand {
		return r.registerOnDemand(ctx, &agent)
	}

	replicas := ptr.Deref(agent.Spec.Replicas, 1)
	log.Info("Reconciling Agent",
		"image", agent.Spec.Runtime.Image,
		"desiredReplicas", replicas,
		"generation", agent.Generation,
	)

	var deployment *appsv1.Deployment
	var deploymentErr error
	effective, err := r.resolveSecurity(ctx, &agent)
	if err != nil {
		deploymentErr = errors.Join(errProfileUnavailable, err, r.stopAgent(ctx, &agent))
	} else if err := r.reconcileEgress(ctx, effective); err != nil {
		deploymentErr = errors.Join(errEgressBlocked, err, r.stopIfRestricted(ctx, effective))
	} else {
		deployment, deploymentErr = r.reconcileDeployment(ctx, effective)
	}
	var service *corev1.Service
	var serviceErr error
	if deploymentErr == nil {
		service, serviceErr = r.reconcileService(ctx, &agent)
	}
	// Report partial progress even when a child failed, and preserve the retry.
	before := agent.Status.DeepCopy()
	setAgentStatus(&agent, deployment, service, deploymentErr, serviceErr)
	var statusErr error
	if !equality.Semantic.DeepEqual(*before, agent.Status) {
		statusErr = r.Status().Update(ctx, &agent)
	}
	return ctrl.Result{}, errors.Join(deploymentErr, serviceErr, statusErr)
}

// SetupWithManager sets up the controller with the Manager.
func (r *AgentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	indexer := mgr.GetFieldIndexer()
	if err := indexer.IndexField(context.Background(), &agentsv1alpha1.Agent{}, profileIndex, indexProfileReference); err != nil {
		return err
	}
	// Only start a watch when the optional API is served. Keep watching for
	// cleanup even if the operator has disabled new domain policies.
	gvk := ciliumv2.SchemeGroupVersion.WithKind(ciliumv2.CNPKindDefinition)
	_, err := mgr.GetRESTMapper().RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil && !meta.IsNoMatchError(err) {
		return err
	}
	r.ciliumAvailable = err == nil
	builder := ctrl.NewControllerManagedBy(mgr).
		For(&agentsv1alpha1.Agent{}).
		Watches(&agentsv1alpha1.SecurityProfile{}, handler.EnqueueRequestsFromMapFunc(r.agentsForProfile)).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Named("agent")
	if r.ciliumAvailable {
		builder.Owns(&ciliumv2.CiliumNetworkPolicy{})
	}
	return builder.Complete(r)
}
