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

// Reconcile records the Job identity before allowing any execution. A terminal
// run only performs cleanup, even when the Job has already disappeared.
func (r *AgentRunReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var run api.AgentRun
	if err := r.Workloads.APIReader.Get(ctx, req.NamespacedName, &run); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !run.DeletionTimestamp.IsZero() || run.Status.FinishedAt != nil {
		return r.cleanup(ctx, &run)
	}
	// Keep the policy owner alive until foreground deletion drains Job Pods.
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

func (r *AgentRunReconciler) advance(ctx context.Context, run *api.AgentRun) (ctrl.Result, error) {
	job := &batchv1.Job{}
	err := r.Workloads.APIReader.Get(ctx, policyKey(run), job)
	if apierrors.IsNotFound(err) {
		if run.Status.JobUID != "" {
			return finishRun(run, api.RunFailed, "JobLost", "The recorded Job disappeared before completion")
		}
		if time.Since(run.CreationTimestamp.Time) >= preparationTimeout {
			return preparationTimedOut(run)
		}
		return r.prepare(ctx, run)
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	if !metav1.IsControlledBy(job, run) || (run.Status.JobUID != "" && job.UID != run.Status.JobUID) {
		return finishRun(run, api.RunFailed, "JobConflict", "Job identity does not match this run")
	}
	if !job.DeletionTimestamp.IsZero() {
		return finishRun(run, api.RunFailed, "JobDeleted", "Job was deleted before completion")
	}
	if run.Status.JobUID == "" {
		// Recover a successful create whose status write was interrupted.
		return r.recordJob(ctx, run, job)
	}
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
		return finishRun(run, api.RunFailed, "AgentChanged", "Agent identity or generation changed before Job creation")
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
	job, err := jobForRun(run, effective, runtime)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Persist the expected snapshot before creation. Recovery must never trust
	// an existing Job's mutable annotations as the source of intent.
	if run.Status.SnapshotDigest == "" {
		run.Status.AgentUID = agent.UID
		run.Status.AgentGeneration = agent.Generation
		run.Status.SnapshotDigest = snapshotDigest(job)
		return pendingRun(run, "TemplatePinned", "Ready to create the suspended Job")
	}
	if run.Status.SnapshotDigest != snapshotDigest(job) {
		return finishRun(run, api.RunFailed, "TemplateChanged", "Agent or egress settings changed during preparation")
	}
	if err := r.Workloads.Create(ctx, job); err != nil {
		if apierrors.IsInvalid(err) || apierrors.IsRequestEntityTooLargeError(err) {
			return finishRun(run, api.RunFailed, "InvalidJob", "The API rejected the rendered Job")
		}
		return ctrl.Result{}, err
	}
	return r.recordJob(ctx, run, job)
}

func preparationTimedOut(run *api.AgentRun) (ctrl.Result, error) {
	return finishRun(run, api.RunFailed, "PreparationTimedOut", "Job preparation exceeded ten minutes")
}

func (r *AgentRunReconciler) recordJob(ctx context.Context, run *api.AgentRun, job *batchv1.Job) (ctrl.Result, error) {
	if !metav1.IsControlledBy(job, run) {
		return finishRun(run, api.RunFailed, "JobConflict", "Job owner does not match this run")
	}
	run.Status.JobName = job.Name
	run.Status.JobUID = job.UID
	if _, ok := verifiedSnapshot(run, job); !ok {
		return r.stopJob(ctx, run, job, "InvalidSnapshot", "Job does not match the pinned run template")
	}
	if !ptr.Deref(job.Spec.Suspend, false) {
		return r.stopJob(ctx, run, job, "UnexpectedRelease", "Job started before its identity was recorded")
	}
	return pendingRun(run, "JobCreated", "Waiting for execution policies")
}

func (r *AgentRunReconciler) startOrMonitor(ctx context.Context, run *api.AgentRun, job *batchv1.Job) (ctrl.Result, error) {
	suspended := ptr.Deref(job.Spec.Suspend, false)
	released := job.Annotations[releasedKey] == string(run.UID)
	if suspended && (released || run.Status.Phase == api.RunRunning || job.Status.StartTime != nil) {
		return r.stopJob(ctx, run, job, "JobSuspended", "Job was suspended after starting")
	}
	if !suspended && !released {
		return r.stopJob(ctx, run, job, "UnexpectedRelease", "Job was released outside the controller")
	}
	if suspended && time.Since(run.CreationTimestamp.Time) >= preparationTimeout {
		return preparationTimedOut(run)
	}
	snapshot, ok := verifiedSnapshot(run, job)
	if !ok {
		return r.stopJob(ctx, run, job, "InvalidSnapshot", "Job does not match the pinned run template")
	}
	target := policyTarget{owner: run, labels: runLabels(run), egress: snapshot.Egress}
	if err := r.Workloads.reconcilePolicies(ctx, target); err != nil {
		if suspended {
			return pendingRun(run, "PolicyPending", "Waiting for verified execution policies")
		}
		return r.stopJob(ctx, run, job, "PolicyUnavailable", "Stopped Job because its policy could not be verified")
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

func (r *AgentRunReconciler) stopJob(ctx context.Context, run *api.AgentRun, job *batchv1.Job, reason, message string) (ctrl.Result, error) {
	if err := r.deleteJob(ctx, job); err != nil {
		return ctrl.Result{}, err
	}
	return finishRun(run, api.RunFailed, reason, message)
}

func (r *AgentRunReconciler) deleteJob(ctx context.Context, job *batchv1.Job) error {
	guard := client.Preconditions{UID: &job.UID, ResourceVersion: &job.ResourceVersion}
	return client.IgnoreNotFound(r.Workloads.Delete(ctx, job, guard, client.PropagationPolicy(metav1.DeletePropagationForeground)))
}

func (r *AgentRunReconciler) cleanup(ctx context.Context, run *api.AgentRun) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(run, runFinalizer) {
		return ctrl.Result{}, nil
	}
	if run.DeletionTimestamp.IsZero() && run.Status.JobUID != "" {
		ttl := time.Duration(ptr.Deref(run.Spec.TTLSecondsAfterFinished, 300)) * time.Second
		if remaining := time.Until(run.Status.FinishedAt.Add(ttl)); remaining > 0 {
			return ctrl.Result{RequeueAfter: remaining}, nil
		}
	}
	job := &batchv1.Job{}
	err := r.Workloads.APIReader.Get(ctx, policyKey(run), job)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	if err == nil && (run.Status.JobUID == "" || job.UID == run.Status.JobUID) && metav1.IsControlledBy(job, run) {
		if job.DeletionTimestamp.IsZero() {
			if err := r.deleteJob(ctx, job); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if err := r.Workloads.reconcilePolicies(ctx, policyTarget{owner: run}); err != nil {
		return ctrl.Result{}, err
	}
	patch := client.MergeFromWithOptions(run.DeepCopy(), client.MergeFromWithOptimisticLock{})
	controllerutil.RemoveFinalizer(run, runFinalizer)
	return ctrl.Result{}, client.IgnoreNotFound(r.Workloads.Patch(ctx, run, patch))
}

func (r *AgentRunReconciler) SetupWithManager(mgr ctrl.Manager) error {
	builder := ctrl.NewControllerManagedBy(mgr).For(&api.AgentRun{}).
		Owns(&batchv1.Job{}).Owns(&networkingv1.NetworkPolicy{}).Named("agentrun")
	if r.Workloads.ciliumAvailable {
		builder.Owns(&ciliumv2.CiliumNetworkPolicy{})
	}
	return builder.Complete(r)
}

// Job annotations remain mutable, so the run's status pins their expected digest.
const snapshotKey = "agents.kohort.dev/run-template"
const runLabel = "agents.kohort.dev/run-uid"

type runSnapshot struct {
	AgentUID   types.UID       `json:"agentUID"`
	Generation int64           `json:"generation"`
	Egress     *api.EgressSpec `json:"egress,omitempty"`
}

func snapshotDigest(job *batchv1.Job) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(job.Annotations[snapshotKey])))
}

func verifiedSnapshot(run *api.AgentRun, job *batchv1.Job) (runSnapshot, bool) {
	var snapshot runSnapshot
	if job.Spec.Template.Labels[runLabel] != string(run.UID) || snapshotDigest(job) != run.Status.SnapshotDigest {
		return snapshot, false
	}
	err := json.Unmarshal([]byte(job.Annotations[snapshotKey]), &snapshot)
	return snapshot, err == nil && snapshot.AgentUID == run.Status.AgentUID && snapshot.Generation == run.Status.AgentGeneration
}

func runLabels(run *api.AgentRun) map[string]string {
	return map[string]string{runLabel: string(run.UID)}
}

func jobForRun(run *api.AgentRun, agent *api.Agent, runtime *api.AgentRuntime) (*batchv1.Job, error) {
	pod := workloadPodSpec(agent, workloadContainer(*runtime)).WithRestartPolicy(corev1.RestartPolicyNever)
	data, err := json.Marshal(pod)
	if err != nil {
		return nil, err
	}
	var spec corev1.PodSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, err
	}

	snapshot := runSnapshot{AgentUID: agent.UID, Generation: agent.Generation, Egress: serviceTarget(agent).egress}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return nil, err
	}
	owner := metav1.NewControllerRef(run, api.SchemeGroupVersion.WithKind("AgentRun"))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: run.Namespace, Name: policyKey(run).Name, Labels: runLabels(run),
			Annotations:     map[string]string{snapshotKey: string(encoded)},
			OwnerReferences: []metav1.OwnerReference{*owner},
		},
		Spec: batchv1.JobSpec{
			Suspend: new(true), BackoffLimit: new(int32(0)), ActiveDeadlineSeconds: new(run.Spec.TimeoutSeconds),
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: runLabels(run)}, Spec: spec},
		},
	}
	return job, nil
}
