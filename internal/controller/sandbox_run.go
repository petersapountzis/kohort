package controller

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	sandboxv1 "sigs.k8s.io/agent-sandbox/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

func (r *AgentRunReconciler) monitorSandbox(ctx context.Context, run *api.AgentRun, box *sandboxv1.Sandbox) (ctrl.Result, error) {
	snapshot, ok := verifiedSnapshot(run, box)
	if !ok || box.Spec.ShutdownPolicy == nil || *box.Spec.ShutdownPolicy != sandboxv1.ShutdownPolicyRetain {
		return r.stopRun(ctx, run, box, "InvalidSnapshot", "Sandbox does not match the pinned run template")
	}
	suspended := box.Spec.OperatingMode == sandboxv1.SandboxOperatingModeSuspended
	if suspended {
		if box.Annotations[releasedKey] != "" || run.Status.Phase == api.RunRunning || box.Spec.ShutdownTime != nil {
			return r.stopRun(ctx, run, box, "SandboxSuspended", "Sandbox was suspended after starting")
		}
		if time.Since(run.CreationTimestamp.Time) >= preparationTimeout {
			return preparationTimedOut(run)
		}
		if currentSandboxCondition(box, sandboxv1.SandboxConditionSuspended) == nil {
			return pendingRun(run, "SandboxPending", "Waiting for the Sandbox controller to confirm suspension")
		}
	} else {
		if !validRelease(run, box) {
			return r.stopRun(ctx, run, box, "UnexpectedRelease", "Sandbox release or deadline does not match this run")
		}
		if done := currentSandboxCondition(box, sandboxv1.SandboxConditionFinished); done != nil {
			return completeSandbox(run, done)
		}
		if !box.Spec.ShutdownTime.After(time.Now()) {
			return r.stopRun(ctx, run, box, "DeadlineExceeded", "Sandbox exceeded the execution deadline")
		}
	}

	target := policyTarget{owner: run, labels: runLabels(run), egress: snapshot.Egress}
	if err := r.Workloads.reconcilePolicies(ctx, target); err != nil {
		if suspended {
			return pendingRun(run, "PolicyPending", "Waiting for verified execution policies")
		}
		return r.stopRun(ctx, run, box, "PolicyUnavailable", "Stopped Sandbox because its policy could not be verified")
	}
	if suspended {
		class := box.Spec.PodTemplate.Spec.RuntimeClassName
		if class == nil || r.Workloads.checkSandbox(ctx, &api.SandboxSpec{RuntimeClassName: *class}) != nil {
			return pendingRun(run, "SandboxUnavailable", "Waiting for the requested Sandbox runtime")
		}
		if err := r.releaseSandbox(ctx, run, box); err != nil {
			return ctrl.Result{}, err
		}
	}
	run.Status.Phase = api.RunRunning
	run.Status.Reason = "SandboxActive"
	run.Status.Message = "Sandbox released for execution"
	return ctrl.Result{RequeueAfter: time.Until(box.Spec.ShutdownTime.Time)}, nil
}

// Release is a single optimistic write. The absolute Sandbox deadline covers
// unschedulable Pods and persists even while Kohort is offline.
func (r *AgentRunReconciler) releaseSandbox(ctx context.Context, run *api.AgentRun, box *sandboxv1.Sandbox) error {
	patch := client.MergeFromWithOptions(box.DeepCopy(), client.MergeFromWithOptimisticLock{})
	start := time.Now().Truncate(time.Second)
	box.Annotations[releasedKey] = string(run.UID)
	box.Spec.OperatingMode = sandboxv1.SandboxOperatingModeRunning
	box.Spec.ShutdownTime = new(metav1.NewTime(start.Add(time.Duration(run.Spec.TimeoutSeconds) * time.Second)))
	if err := r.Workloads.Patch(ctx, box, patch, client.FieldValidation("Strict")); err != nil {
		return err
	}
	run.Status.StartedAt = new(metav1.NewTime(start))
	return nil
}

// Recover the start time after an interrupted status write without extending
// the original deadline or authorizing a second release.
func validRelease(run *api.AgentRun, box *sandboxv1.Sandbox) bool {
	if box.Annotations[releasedKey] != string(run.UID) || box.Spec.ShutdownTime == nil {
		return false
	}
	start := metav1.NewTime(box.Spec.ShutdownTime.Add(-time.Duration(run.Spec.TimeoutSeconds) * time.Second))
	if run.Status.StartedAt == nil {
		run.Status.StartedAt = &start
	}
	return run.Status.StartedAt.Equal(&start)
}

func completeSandbox(run *api.AgentRun, done *metav1.Condition) (ctrl.Result, error) {
	switch done.Reason {
	case sandboxv1.SandboxReasonPodSucceeded:
		return finishRun(run, api.RunSucceeded, "SandboxComplete", "Sandbox Pod completed successfully")
	case sandboxv1.SandboxReasonPodFailed:
		return finishRun(run, api.RunFailed, "SandboxFailed", "Sandbox Pod failed")
	default:
		return finishRun(run, api.RunFailed, "UnknownOutcome", "Sandbox reported an unrecognized terminal condition")
	}
}

// The Sandbox controller normally replaces a deleted Pod. Once an outcome
// is durable, gate future Pods to prevent re-execution if a retained Pod is deleted.
// The completed Pod is unchanged by template edits.
func (r *AgentRunReconciler) retainSandbox(ctx context.Context, box *sandboxv1.Sandbox, until time.Time) error {
	const gate = "agents.kohort.dev/run-finished"
	pod := &box.Spec.PodTemplate.Spec
	for _, g := range pod.SchedulingGates {
		if g.Name == gate {
			return nil
		}
	}
	patch := client.MergeFromWithOptions(box.DeepCopy(), client.MergeFromWithOptimisticLock{})
	pod.SchedulingGates = append(pod.SchedulingGates, corev1.PodSchedulingGate{Name: gate})
	// Keep logs for the configured TTL, even for a short execution timeout.
	box.Spec.ShutdownTime = new(metav1.NewTime(until))
	return r.Workloads.Patch(ctx, box, patch, client.FieldValidation("Strict"))
}
