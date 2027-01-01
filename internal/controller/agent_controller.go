package controller

import (
	"context"
	"errors"
	"time"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	nodev1 "k8s.io/api/node/v1"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	sandboxv1 "sigs.k8s.io/agent-sandbox/api/v1beta1"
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
	sandboxAvailable     bool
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

// +kubebuilder:rbac:groups=agents.x-k8s.io,resources=sandboxes,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=node.k8s.io,resources=runtimeclasses,verbs=get;list;watch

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

	workload, workloadErr := r.reconcileServiceWorkload(ctx, &agent)
	var service *corev1.Service
	var serviceErr error
	if workloadErr == nil {
		service, serviceErr = r.reconcileService(ctx, &agent)
	}
	// Report partial progress even when a child failed, and preserve the retry.
	before := agent.Status.DeepCopy()
	setAgentStatus(&agent, workload, service, workloadErr, serviceErr)
	var statusErr error
	if !equality.Semantic.DeepEqual(*before, agent.Status) {
		statusErr = r.Status().Update(ctx, &agent)
	}
	result := ctrl.Result{}
	if workload.draining {
		result.RequeueAfter = time.Second
	}
	return result, errors.Join(workloadErr, serviceErr, statusErr)
}

func (r *AgentReconciler) reconcileServiceWorkload(ctx context.Context, agent *agentsv1alpha1.Agent) (serviceWorkload, error) {
	// A change of backend may also relax egress. Keep the old policies until
	// the previous controller and its Pods have finished foreground deletion.
	if agent.Spec.Sandbox != nil {
		if waiting, err := r.drainChild(ctx, agent, &appsv1.Deployment{}); err != nil || waiting {
			return serviceWorkload{draining: waiting, message: "Draining the previous Deployment"}, err
		}
	} else if waiting, err := r.drainSandboxes(ctx, agent); err != nil || waiting {
		return serviceWorkload{draining: waiting, message: "Draining the previous Sandboxes"}, err
	}

	effective, err := r.resolveSecurity(ctx, agent)
	if err != nil {
		return serviceWorkload{}, errors.Join(errProfileUnavailable, err, r.stopAgent(ctx, agent))
	}
	// Do not leave a previous, potentially broader credential projection running.
	if err := validateMounts(effective); err != nil {
		return serviceWorkload{}, errors.Join(err, r.stopAgent(ctx, agent))
	}
	if err := r.reconcileEgress(ctx, effective); err != nil {
		return serviceWorkload{}, errors.Join(errEgressBlocked, err, r.stopIfRestricted(ctx, effective))
	}
	if effective.Spec.Sandbox != nil {
		if err := r.checkSandbox(ctx, effective.Spec.Sandbox); err != nil {
			_, stopErr := r.drainSandboxes(ctx, agent)
			return serviceWorkload{}, errors.Join(err, stopErr)
		}
		return r.reconcileSandboxes(ctx, effective)
	}
	deployment, err := r.reconcileDeployment(ctx, effective)
	if err != nil {
		return serviceWorkload{}, err
	}
	return deploymentState(deployment, ptr.Deref(agent.Spec.Replicas, 1)), nil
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
	gvk = sandboxv1.GroupVersion.WithKind(sandboxv1.SandboxKind)
	_, err = mgr.GetRESTMapper().RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil && !meta.IsNoMatchError(err) {
		return err
	}
	r.sandboxAvailable = err == nil
	if r.sandboxAvailable {
		if err := indexer.IndexField(context.Background(), &sandboxv1.Sandbox{}, sandboxOwnerIndex, indexSandboxOwner); err != nil {
			return err
		}
		if err := indexer.IndexField(context.Background(), &agentsv1alpha1.Agent{}, runtimeClassIndex, indexRuntimeClass); err != nil {
			return err
		}
		builder.Owns(&sandboxv1.Sandbox{}).
			Watches(&nodev1.RuntimeClass{}, handler.EnqueueRequestsFromMapFunc(r.agentsForRuntimeClass))
	}
	return builder.Complete(r)
}
