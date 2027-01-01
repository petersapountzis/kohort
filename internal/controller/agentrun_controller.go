package controller

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	sandboxv1 "sigs.k8s.io/agent-sandbox/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
	"github.com/petersapountzis/kohort/internal/parameters"
)

// AgentRunReconciler shares workload security and policy enforcement with Services.
type AgentRunReconciler struct {
	Workloads *AgentReconciler
}

// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agentruns,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agentruns/status,verbs=get;update
// +kubebuilder:rbac:groups=agents.kohort.dev,resources=agentruns/finalizers,verbs=update
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;patch;delete

const (
	runFinalizer       = "agents.kohort.dev/run-cleanup"
	preparationTimeout = 10 * time.Minute
	releasedKey        = "agents.kohort.dev/released"
)

// Reconcile records the workload identity before allowing any execution. A terminal
// run only performs cleanup, even when the workload has already disappeared.
func (r *AgentRunReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var run api.AgentRun
	if err := r.Workloads.APIReader.Get(ctx, req.NamespacedName, &run); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !run.DeletionTimestamp.IsZero() || run.Status.FinishedAt != nil {
		return r.cleanup(ctx, &run)
	}
	// Keep the policy owner alive until foreground deletion drains workload Pods.
	if !controllerutil.ContainsFinalizer(&run, runFinalizer) {
		patch := client.MergeFromWithOptions(run.DeepCopy(), client.MergeFromWithOptimisticLock{})
		controllerutil.AddFinalizer(&run, runFinalizer)
		if err := r.Workloads.Patch(ctx, &run, patch); err != nil {
			return ctrl.Result{}, err
		}
	}

	before := run.Status.DeepCopy()
	result, err := r.advance(ctx, &run)
	if !equality.Semantic.DeepEqual(*before, run.Status) {
		if updateErr := r.Workloads.Status().Update(ctx, &run); updateErr != nil {
			return ctrl.Result{}, errors.Join(err, updateErr)
		}
	}
	if run.Status.FinishedAt != nil {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return result, err
}

func finishRun(run *api.AgentRun, phase api.AgentRunPhase, reason, message string) (ctrl.Result, error) {
	run.Status.Phase = phase
	run.Status.Reason = reason
	run.Status.Message = message
	run.Status.FinishedAt = new(metav1.Now())
	return ctrl.Result{}, nil
}

func pendingRun(run *api.AgentRun, reason, message string) (ctrl.Result, error) {
	run.Status.Phase = api.RunPending
	run.Status.Reason = reason
	run.Status.Message = message
	return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
}

// Once pinned, the run follows this child even if the Agent is edited or deleted.
func runChild(run *api.AgentRun) (client.Object, types.UID, string) {
	if run.Status.SandboxName != "" {
		return &sandboxv1.Sandbox{}, run.Status.SandboxUID, sandboxv1.SandboxKind
	}
	return &batchv1.Job{}, run.Status.JobUID, "Job"
}

func (r *AgentRunReconciler) advance(ctx context.Context, run *api.AgentRun) (ctrl.Result, error) {
	child, uid, kind := runChild(run)
	err := r.Workloads.APIReader.Get(ctx, policyKey(run), child)
	if apierrors.IsNotFound(err) {
		if uid != "" {
			return finishRun(run, api.RunFailed, kind+"Lost", "The recorded "+kind+" disappeared before completion")
		}
		if time.Since(run.CreationTimestamp.Time) >= preparationTimeout {
			return preparationTimedOut(run)
		}
		return r.prepare(ctx, run)
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	if !metav1.IsControlledBy(child, run) || (uid != "" && child.GetUID() != uid) {
		return finishRun(run, api.RunFailed, kind+"Conflict", kind+" identity does not match this run")
	}
	if child.GetDeletionTimestamp() != nil {
		return finishRun(run, api.RunFailed, kind+"Deleted", kind+" was deleted before completion")
	}
	if uid == "" {
		// Recover a successful create whose status write was interrupted.
		return r.recordChild(ctx, run, child)
	}
	if box, ok := child.(*sandboxv1.Sandbox); ok {
		return r.monitorSandbox(ctx, run, box)
	}
	return r.monitorJob(ctx, run, child.(*batchv1.Job))
}

func (r *AgentRunReconciler) monitorJob(ctx context.Context, run *api.AgentRun, job *batchv1.Job) (ctrl.Result, error) {
	if job.Status.StartTime != nil {
		run.Status.StartedAt = job.Status.StartTime.DeepCopy()
	}
	for _, condition := range job.Status.Conditions {
		if condition.Status != corev1.ConditionTrue {
			continue
		}
		switch condition.Type {
		case batchv1.JobComplete:
			return finishRun(run, api.RunSucceeded, "JobComplete", "Job completed successfully")
		case batchv1.JobFailed:
			return finishRun(run, api.RunFailed, "JobFailed", condition.Reason)
		}
	}
	return r.startOrMonitor(ctx, run, job)
}

func (r *AgentRunReconciler) prepare(ctx context.Context, run *api.AgentRun) (ctrl.Result, error) {
	key := client.ObjectKey{Namespace: run.Namespace, Name: run.Spec.AgentRef.Name}
	var agent api.Agent
	err := r.Workloads.APIReader.Get(ctx, key, &agent)
	if apierrors.IsNotFound(err) || !agent.DeletionTimestamp.IsZero() {
		return finishRun(run, api.RunFailed, "AgentNotFound", "The referenced Agent does not exist")
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	if expected := run.Spec.ExpectedAgent; expected != nil && (expected.UID != agent.UID || expected.Generation != agent.Generation) {
		return finishRun(run, api.RunFailed, "AgentChanged", "Agent identity or generation changed before workload creation")
	}
	if agent.Spec.Execution.Mode != api.ExecutionOnDemand {
		return finishRun(run, api.RunFailed, "InvalidMode", "AgentRun requires an OnDemand Agent")
	}
	if err := parameters.Validate(&agent.Spec); err != nil {
		return finishRun(run, api.RunFailed, "InvalidTemplate", err.Error())
	}
	runtime, err := parameters.Render(&agent.Spec, run.Spec.Parameters)
	if err != nil {
		return finishRun(run, api.RunFailed, "InvalidParameters", err.Error())
	}

	ready := meta.FindStatusCondition(agent.Status.Conditions, api.ConditionReady)
	if ready == nil || ready.ObservedGeneration != agent.Generation || ready.Status != metav1.ConditionTrue {
		return pendingRun(run, "AgentNotReady", "Waiting for the current Agent to be registered")
	}
	effective, err := r.Workloads.resolveRunTemplate(ctx, &agent)
	if err != nil {
		return pendingRun(run, "TemplateUnavailable", "Waiting for workload security settings")
	}
	return r.createRunWorkload(ctx, run, effective, runtime)
}

func (r *AgentRunReconciler) createRunWorkload(ctx context.Context, run *api.AgentRun, agent *api.Agent, runtime *api.AgentRuntime) (ctrl.Result, error) {
	child, err := workloadForRun(run, agent, runtime)
	if err != nil {
		return ctrl.Result{}, err
	}
	digest, err := snapshotDigest(child)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Persist the expected backend and snapshot before creation. Recovery must
	// never trust a child's mutable annotations as the source of intent.
	if run.Status.SnapshotDigest == "" {
		run.Status.AgentUID = agent.UID
		run.Status.AgentGeneration = agent.Generation
		run.Status.SnapshotDigest = digest
		if agent.Spec.Sandbox != nil {
			run.Status.SandboxName = child.GetName()
		}
		return pendingRun(run, "TemplatePinned", "Ready to create the suspended workload")
	}
	if (run.Status.SandboxName != "") != (agent.Spec.Sandbox != nil) || run.Status.SnapshotDigest != digest {
		return finishRun(run, api.RunFailed, "TemplateChanged", "Agent or security settings changed during preparation")
	}
	if err := r.Workloads.Create(ctx, child, client.FieldValidation("Strict")); err != nil {
		if apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) || apierrors.IsRequestEntityTooLargeError(err) {
			_, _, kind := runChild(run)
			return finishRun(run, api.RunFailed, "Invalid"+kind, "The API rejected the rendered "+kind)
		}
		return ctrl.Result{}, err
	}
	return r.recordChild(ctx, run, child)
}

func preparationTimedOut(run *api.AgentRun) (ctrl.Result, error) {
	return finishRun(run, api.RunFailed, "PreparationTimedOut", "Workload preparation exceeded ten minutes")
}

func (r *AgentRunReconciler) recordChild(ctx context.Context, run *api.AgentRun, child client.Object) (ctrl.Result, error) {
	_, _, kind := runChild(run)
	if !metav1.IsControlledBy(child, run) {
		return finishRun(run, api.RunFailed, kind+"Conflict", kind+" owner does not match this run")
	}
	var suspended bool
	switch obj := child.(type) {
	case *sandboxv1.Sandbox:
		run.Status.SandboxUID = obj.UID
		suspended = obj.Spec.OperatingMode == sandboxv1.SandboxOperatingModeSuspended
	case *batchv1.Job:
		run.Status.JobName, run.Status.JobUID = obj.Name, obj.UID
		suspended = ptr.Deref(obj.Spec.Suspend, false)
	}
	if _, ok := verifiedSnapshot(run, child); !ok {
		return r.stopRun(ctx, run, child, "InvalidSnapshot", kind+" does not match the pinned run template")
	}
	if !suspended || child.GetAnnotations()[releasedKey] != "" {
		return r.stopRun(ctx, run, child, "UnexpectedRelease", kind+" started before its identity was recorded")
	}
	return pendingRun(run, kind+"Created", "Waiting for execution policies")
}

func (r *AgentRunReconciler) startOrMonitor(ctx context.Context, run *api.AgentRun, job *batchv1.Job) (ctrl.Result, error) {
	suspended := ptr.Deref(job.Spec.Suspend, false)
	released := job.Annotations[releasedKey] == string(run.UID)
	if suspended && (released || run.Status.Phase == api.RunRunning || job.Status.StartTime != nil) {
		return r.stopRun(ctx, run, job, "JobSuspended", "Job was suspended after starting")
	}
	if !suspended && !released {
		return r.stopRun(ctx, run, job, "UnexpectedRelease", "Job was released outside the controller")
	}
	if suspended && time.Since(run.CreationTimestamp.Time) >= preparationTimeout {
		return preparationTimedOut(run)
	}
	snapshot, ok := verifiedSnapshot(run, job)
	if !ok {
		return r.stopRun(ctx, run, job, "InvalidSnapshot", "Job does not match the pinned run template")
	}
	target := policyTarget{owner: run, labels: runLabels(run), egress: snapshot.Egress}
	if err := r.Workloads.reconcilePolicies(ctx, target); err != nil {
		if suspended {
			return pendingRun(run, "PolicyPending", "Waiting for verified execution policies")
		}
		return r.stopRun(ctx, run, job, "PolicyUnavailable", "Stopped Job because its policy could not be verified")
	}
	if suspended {
		// Mark the release atomically with unsuspension. A failed status write
		// must not allow the same Job to be released again after suspension.
		patch := client.MergeFromWithOptions(job.DeepCopy(), client.MergeFromWithOptimisticLock{})
		job.Annotations[releasedKey] = string(run.UID)
		job.Spec.Suspend = new(false)
		if err := r.Workloads.Patch(ctx, job, patch); err != nil {
			return ctrl.Result{}, err
		}
	}
	run.Status.Phase = api.RunRunning
	run.Status.Reason = "JobActive"
	run.Status.Message = "Job released for execution"
	return ctrl.Result{}, nil
}

func (r *AgentRunReconciler) stopRun(ctx context.Context, run *api.AgentRun, child client.Object, reason, message string) (ctrl.Result, error) {
	if err := r.Workloads.deleteForeground(ctx, child); err != nil {
		return ctrl.Result{}, err
	}
	return finishRun(run, api.RunFailed, reason, message)
}

func (r *AgentRunReconciler) cleanup(ctx context.Context, run *api.AgentRun) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(run, runFinalizer) {
		return ctrl.Result{}, nil
	}
	child, uid, _ := runChild(run)
	err := r.Workloads.APIReader.Get(ctx, policyKey(run), child)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	if err == nil && (uid == "" || child.GetUID() == uid) && metav1.IsControlledBy(child, run) {
		return r.drainRunWorkload(ctx, run, child, uid != "")
	}
	if err := r.Workloads.reconcilePolicies(ctx, policyTarget{owner: run}); err != nil {
		return ctrl.Result{}, err
	}
	patch := client.MergeFromWithOptions(run.DeepCopy(), client.MergeFromWithOptimisticLock{})
	controllerutil.RemoveFinalizer(run, runFinalizer)
	return ctrl.Result{}, client.IgnoreNotFound(r.Workloads.Patch(ctx, run, patch))
}

func (r *AgentRunReconciler) drainRunWorkload(ctx context.Context, run *api.AgentRun, child client.Object, recorded bool) (ctrl.Result, error) {
	draining := ctrl.Result{RequeueAfter: time.Second}
	if child.GetDeletionTimestamp() != nil {
		return draining, nil
	}
	if run.DeletionTimestamp.IsZero() && recorded {
		ttl := time.Duration(ptr.Deref(run.Spec.TTLSecondsAfterFinished, 300)) * time.Second
		until := run.Status.FinishedAt.Add(ttl)
		if remaining := time.Until(until); remaining > 0 {
			if box, ok := child.(*sandboxv1.Sandbox); ok {
				if err := r.retainSandbox(ctx, box, until); err != nil {
					return ctrl.Result{}, err
				}
			}
			return ctrl.Result{RequeueAfter: remaining}, nil
		}
	}
	return draining, r.Workloads.deleteForeground(ctx, child)
}

func (r *AgentRunReconciler) SetupWithManager(mgr ctrl.Manager) error {
	builder := ctrl.NewControllerManagedBy(mgr).For(&api.AgentRun{}).
		Owns(&batchv1.Job{}).Owns(&networkingv1.NetworkPolicy{}).Named("agentrun")
	if r.Workloads.ciliumAvailable {
		builder.Owns(&ciliumv2.CiliumNetworkPolicy{})
	}
	if r.Workloads.sandboxAvailable {
		builder.Owns(&sandboxv1.Sandbox{})
	}
	return builder.Complete(r)
}

// Workload annotations remain mutable, so the run's status pins their expected digest.
const snapshotKey = "agents.kohort.dev/run-template"
const runLabel = "agents.kohort.dev/run-uid"

type runSnapshot struct {
	AgentUID   types.UID       `json:"agentUID"`
	Generation int64           `json:"generation"`
	Egress     *api.EgressSpec `json:"egress,omitempty"`
}

func snapshotDigest(child client.Object) (string, error) {
	data := []byte(child.GetAnnotations()[snapshotKey])
	if box, ok := child.(*sandboxv1.Sandbox); ok {
		// Unlike a Job, a Sandbox has a mutable Pod template. Bind the full
		// blueprint, leaving only operating mode and expiry for release.
		blueprint, err := json.Marshal(box.Spec.SandboxBlueprint)
		if err != nil {
			return "", err
		}
		data = append(append(data, 0), blueprint...)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func verifiedSnapshot(run *api.AgentRun, child client.Object) (runSnapshot, bool) {
	var snapshot runSnapshot
	var labels map[string]string
	switch obj := child.(type) {
	case *batchv1.Job:
		labels = obj.Spec.Template.Labels
	case *sandboxv1.Sandbox:
		labels = obj.Spec.PodTemplate.ObjectMeta.Labels
	}
	digest, err := snapshotDigest(child)
	if err != nil || labels[runLabel] != string(run.UID) || digest != run.Status.SnapshotDigest {
		return snapshot, false
	}
	err = json.Unmarshal([]byte(child.GetAnnotations()[snapshotKey]), &snapshot)
	return snapshot, err == nil && snapshot.AgentUID == run.Status.AgentUID && snapshot.Generation == run.Status.AgentGeneration
}

func runLabels(run *api.AgentRun) map[string]string {
	return map[string]string{runLabel: string(run.UID)}
}

func runMetadata(run *api.AgentRun, agent *api.Agent) (metav1.ObjectMeta, error) {
	snapshot := runSnapshot{AgentUID: agent.UID, Generation: agent.Generation, Egress: serviceTarget(agent).egress}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return metav1.ObjectMeta{}, err
	}
	owner := metav1.NewControllerRef(run, api.SchemeGroupVersion.WithKind("AgentRun"))
	return metav1.ObjectMeta{
		Namespace: run.Namespace, Name: policyKey(run).Name, Labels: runLabels(run),
		Annotations:     map[string]string{snapshotKey: string(encoded)},
		OwnerReferences: []metav1.OwnerReference{*owner},
	}, nil
}

func workloadForRun(run *api.AgentRun, agent *api.Agent, runtime *api.AgentRuntime) (client.Object, error) {
	spec, err := renderPodSpec(agent, workloadContainer(*runtime), corev1.RestartPolicyNever)
	if err != nil {
		return nil, err
	}
	metadata, err := runMetadata(run, agent)
	if err != nil {
		return nil, err
	}
	if agent.Spec.Sandbox != nil {
		spec.ActiveDeadlineSeconds = new(run.Spec.TimeoutSeconds)
		box := sandboxSpec(agent, spec, runLabels(run))
		box.OperatingMode = sandboxv1.SandboxOperatingModeSuspended
		box.FailedPodPolicy = sandboxv1.FailedPodPolicyRetain
		return &sandboxv1.Sandbox{ObjectMeta: metadata, Spec: box}, nil
	}
	return &batchv1.Job{
		ObjectMeta: metadata,
		Spec: batchv1.JobSpec{
			Suspend: new(true), BackoffLimit: new(int32(0)), ActiveDeadlineSeconds: new(run.Spec.TimeoutSeconds),
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: runLabels(run)}, Spec: spec},
		},
	}, nil
}
