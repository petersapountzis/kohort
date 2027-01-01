package controller

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	sandboxv1 "sigs.k8s.io/agent-sandbox/api/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

const (
	sandboxOwnerIndex = "metadata.agentControllerUID"
	runtimeClassIndex = "spec.sandbox.runtimeClassName"
)

func indexRuntimeClass(obj client.Object) []string {
	spec := obj.(*api.Agent).Spec.Sandbox
	if spec == nil {
		return nil
	}
	return []string{spec.RuntimeClassName}
}

// RuntimeClasses are cluster scoped. Consumers can be in any namespace.
func (r *AgentReconciler) agentsForRuntimeClass(ctx context.Context, class client.Object) []reconcile.Request {
	return r.matchingAgents(ctx, client.MatchingFields{runtimeClassIndex: class.GetName()})
}

var errSandboxUnavailable = errors.New("sandbox unavailable")

func (r *AgentReconciler) checkSandbox(ctx context.Context, spec *api.SandboxSpec) error {
	if !r.sandboxAvailable {
		return fmt.Errorf("%w: install agents.x-k8s.io/v1beta1 Sandbox and restart the Kohort manager", errSandboxUnavailable)
	}
	var class nodev1.RuntimeClass
	if err := r.APIReader.Get(ctx, client.ObjectKey{Name: spec.RuntimeClassName}, &class); err != nil {
		return fmt.Errorf("%w: read RuntimeClass %q: %w", errSandboxUnavailable, spec.RuntimeClassName, err)
	}
	if !class.DeletionTimestamp.IsZero() {
		return fmt.Errorf("%w: RuntimeClass %q is being deleted", errSandboxUnavailable, class.Name)
	}
	return nil
}

// Index by controlling UID so a label edit or a namesake cannot redirect cleanup.
func indexSandboxOwner(obj client.Object) []string {
	owner := metav1.GetControllerOf(obj)
	if owner == nil || owner.Kind != "Agent" || owner.APIVersion != api.SchemeGroupVersion.String() {
		return nil
	}
	return []string{string(owner.UID)}
}

func (r *AgentReconciler) agentSandboxes(ctx context.Context, agent *api.Agent) ([]sandboxv1.Sandbox, error) {
	var list sandboxv1.SandboxList
	err := r.List(ctx, &list, client.InNamespace(agent.Namespace), client.MatchingFields{sandboxOwnerIndex: string(agent.UID)})
	return list.Items, err
}

func (r *AgentReconciler) drainSandboxes(ctx context.Context, agent *api.Agent) (bool, error) {
	if !r.sandboxAvailable {
		return false, nil
	}
	boxes, err := r.agentSandboxes(ctx, agent)
	if err != nil {
		return false, err
	}
	var errs []error
	for i := range boxes {
		if boxes[i].DeletionTimestamp.IsZero() {
			errs = append(errs, r.deleteForeground(ctx, &boxes[i]))
		}
	}
	return len(boxes) > 0, errors.Join(errs...)
}

// The upstream controller owns the Pod. Kohort keeps its existing ClusterIP
// Service and selects the sandboxed Pods with the same labels as a Deployment.
func sandboxSpec(agent *api.Agent, spec corev1.PodSpec, labels map[string]string) sandboxv1.SandboxSpec {
	spec.RuntimeClassName = new(agent.Spec.Sandbox.RuntimeClassName)
	return sandboxv1.SandboxSpec{
		OperatingMode: sandboxv1.SandboxOperatingModeRunning,
		Lifecycle:     sandboxv1.Lifecycle{ShutdownPolicy: new(sandboxv1.ShutdownPolicyRetain)},
		SandboxBlueprint: sandboxv1.SandboxBlueprint{
			Service:         new(false),
			FailedPodPolicy: sandboxv1.FailedPodPolicyRecreate,
			PodTemplate: sandboxv1.PodTemplate{
				ObjectMeta: sandboxv1.PodMetadata{Labels: labels},
				Spec:       spec,
			},
		},
	}
}

func currentSandboxCondition(box *sandboxv1.Sandbox, kind sandboxv1.ConditionType) *metav1.Condition {
	c := meta.FindStatusCondition(box.Status.Conditions, string(kind))
	if c != nil && c.ObservedGeneration == box.Generation && c.Status == metav1.ConditionTrue {
		return c
	}
	return nil
}

// A stable ordinal gives each replica its own Sandbox. Bound creation to one
// missing replica per reconcile, even for an arbitrarily large requested scale.
func (r *AgentReconciler) reconcileSandboxes(ctx context.Context, agent *api.Agent) (serviceWorkload, error) {
	var state serviceWorkload
	boxes, err := r.agentSandboxes(ctx, agent)
	if err != nil {
		return state, err
	}
	pod, err := renderPodSpec(agent, agentContainer(agent.Spec.Runtime), corev1.RestartPolicyAlways)
	if err != nil {
		return state, err
	}
	template := sandboxSpec(agent, pod, agentSelector(agent))
	desired := ptr.Deref(agent.Spec.Replicas, 1)
	prefix := "agent-" + string(agent.UID) + "-"
	present := make(map[int32]bool, len(boxes))
	state.complete = true
	for i := range boxes {
		box := &boxes[i]
		if !box.DeletionTimestamp.IsZero() {
			state.complete, state.draining = false, true
			continue
		}
		suffix, found := strings.CutPrefix(box.Name, prefix)
		ordinal, parseErr := strconv.ParseInt(suffix, 10, 32)
		if !found || parseErr != nil || ordinal < 0 || suffix != strconv.FormatInt(ordinal, 10) || (desired > 0 && ordinal >= int64(desired)) {
			state.complete, state.draining = false, true
			if err := r.deleteForeground(ctx, box); err != nil {
				return state, err
			}
			continue
		}
		present[int32(ordinal)] = true
		ready, err := r.reconcileReplica(ctx, box, template, desired == 0)
		if err != nil {
			return state, err
		}
		state.complete = state.complete && ready
		if ready && desired > 0 {
			state.ready++
		}
	}
	state.available = state.ready
	state.message = fmt.Sprintf("%d ready, %d desired", state.ready, desired)
	if desired == 0 {
		state.message = "Waiting for sandboxed Pods to stop"
	}
	if state.draining {
		return state, nil
	}
	for ordinal := range desired {
		if present[ordinal] {
			continue
		}
		state.complete = false
		owner := metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))
		box := &sandboxv1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: agent.Namespace, Name: prefix + strconv.Itoa(int(ordinal)),
				Labels: agentSelector(agent), OwnerReferences: []metav1.OwnerReference{*owner},
			},
			Spec: template,
		}
		return state, r.Create(ctx, box, client.FieldValidation("Strict"))
	}
	return state, nil
}

func (r *AgentReconciler) reconcileReplica(ctx context.Context, box *sandboxv1.Sandbox, desired sandboxv1.SandboxSpec, pause bool) (bool, error) {
	condition := sandboxv1.SandboxConditionReady
	if pause {
		desired.OperatingMode = sandboxv1.SandboxOperatingModeSuspended
		condition = sandboxv1.SandboxConditionSuspended
	}
	// Updating a Sandbox Pod template does not change a live Pod. Replace
	// the old Sandbox in the foreground before reusing its name or mounts.
	current := box.Spec
	current.OperatingMode = desired.OperatingMode
	if !equality.Semantic.DeepEqual(current, desired) {
		return false, r.deleteForeground(ctx, box)
	}
	if box.Spec.OperatingMode != desired.OperatingMode {
		patch := client.MergeFromWithOptions(box.DeepCopy(), client.MergeFromWithOptimisticLock{})
		box.Spec.OperatingMode = desired.OperatingMode
		return false, r.Patch(ctx, box, patch)
	}
	return currentSandboxCondition(box, condition) != nil, nil
}
