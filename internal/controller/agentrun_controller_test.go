package controller

import (
	"encoding/json"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

var _ = Describe("AgentRun", func() {
	var agent *api.Agent
	var run *api.AgentRun
	var workloads *AgentReconciler
	var controller *AgentRunReconciler
	var step func()
	BeforeEach(func() {
		agent = &api.Agent{ObjectMeta: metav1.ObjectMeta{GenerateName: "review-", Namespace: metav1.NamespaceDefault}, Spec: reviewSpec()}
		run = &api.AgentRun{ObjectMeta: metav1.ObjectMeta{GenerateName: "task-", Namespace: agent.Namespace}, Spec: api.AgentRunSpec{
			Parameters: map[string]apiextensionsv1.JSON{"repo": scalar(`"org/project"`), prNumberParam: scalar("42")},
		}}
		workloads = &AgentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient, NetworkPolicyEnabled: true}
		controller = &AgentRunReconciler{Workloads: workloads}
		step = func() {
			GinkgoHelper()
			key := client.ObjectKeyFromObject(run)
			_, err := controller.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			run = &api.AgentRun{}
			Expect(k8sClient.Get(ctx, key, run)).To(Succeed())
		}
	})
	submit := func() {
		GinkgoHelper()
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, agent)).To(Succeed()) })
		run.Spec.AgentRef.Name = agent.Name
		Expect(k8sClient.Create(ctx, run)).To(Succeed())
		runKey := client.ObjectKeyFromObject(run)
		DeferCleanup(func() {
			for _, child := range []client.Object{&batchv1.Job{}, &networkingv1.NetworkPolicy{}} {
				child.SetNamespace(run.Namespace)
				child.SetName(policyKey(run).Name)
				// envtest has no garbage collector to finish foreground deletion.
				if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(child), child); apierrors.IsNotFound(err) {
					continue
				} else {
					Expect(err).NotTo(HaveOccurred())
				}
				if len(child.GetFinalizers()) > 0 {
					child.SetFinalizers(nil)
					Expect(k8sClient.Update(ctx, child)).To(Succeed())
				}
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, child, client.PropagationPolicy(metav1.DeletePropagationBackground)))).To(Succeed())
			}
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, run))).To(Succeed())
			_, err := controller.Reconcile(ctx, ctrl.Request{NamespacedName: runKey})
			Expect(err).NotTo(HaveOccurred())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, runKey, &api.AgentRun{}))).To(BeTrue())
		})
	}

	prepare := func() *batchv1.Job {
		GinkgoHelper()
		agent.Spec.Security = &api.SecuritySpec{Egress: &api.EgressSpec{Mode: api.EgressDenyAll}}
		submit()
		_, err := workloads.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(agent)})
		Expect(err).NotTo(HaveOccurred())
		step()
		Expect(run.Status.Reason).To(Equal("TemplatePinned"))
		Expect(run.Status.SnapshotDigest).To(HaveLen(64))
		Expect(run.Finalizers).To(ContainElement(runFinalizer))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, policyKey(run), &batchv1.Job{}))).To(BeTrue())
		step()
		job := &batchv1.Job{}
		Expect(k8sClient.Get(ctx, policyKey(run), job)).To(Succeed())
		Expect(run.Status.JobUID).To(Equal(job.UID))
		Expect(*job.Spec.Suspend).To(BeTrue())
		return job
	}

	It("projects the caller identity into run Pods without Kubernetes API credentials", func() {
		agent.Spec.ServiceAccountName = "planner"
		agent.Spec.GatewayClient = &api.GatewayClientSpec{Enabled: true}
		pod := prepare().Spec.Template.Spec
		Expect(pod.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		Expect(pod.ServiceAccountName).To(Equal("planner"))
		Expect(pod.Volumes).To(HaveLen(2))
		token := pod.Volumes[1].Projected.Sources[0].ServiceAccountToken
		Expect(token.Path).To(Equal("token"))
		Expect(token.Audience).To(Equal(api.GatewayAudience))
		Expect(token.ExpirationSeconds).To(HaveValue(Equal(int64(600))))
	})

	DescribeTable("rejects a different Agent revision before allocating a Job", func(replaced bool) {
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, agent)).To(Succeed()) })
		expected := &api.AgentRevision{UID: agent.UID, Generation: agent.Generation}
		if replaced {
			expected.UID = "previous-uid"
		} else {
			expected.Generation++
		}
		run.Spec.AgentRef.Name = agent.Name
		run.Spec.ExpectedAgent = expected
		Expect(k8sClient.Create(ctx, run)).To(Succeed())
		step()
		Expect(run.Status.Reason).To(Equal("AgentChanged"))
		Expect(run.Status.Phase).To(Equal(api.RunFailed))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, policyKey(run), &batchv1.Job{}))).To(BeTrue())
		step()
		Expect(k8sClient.Delete(ctx, run)).To(Succeed())
	},
		Entry("after deletion and recreation", true),
		Entry("after an in-place update", false),
	)

	It("does not accept a Service or invalid parameters as a Job request", func() {
		agent.Spec = api.AgentSpec{Runtime: api.AgentRuntime{Image: "example.invalid/service:v1"}}
		submit()
		step()
		Expect(run.Status.Reason).To(Equal("InvalidMode"))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, policyKey(run), &batchv1.Job{}))).To(BeTrue())
	})

	It("rejects invalid run values before creating workload resources", func() {
		run.Spec.Parameters[prNumberParam] = scalar(`"wrong type"`)
		submit()
		step()
		Expect(run.Status.Reason).To(Equal("InvalidParameters"))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, policyKey(run), &batchv1.Job{}))).To(BeTrue())
	})

	It("pins the template, gates execution on policy and never reruns terminal work", func() {
		job := prepare()
		key := client.ObjectKeyFromObject(agent)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &corev1.Service{}))).To(BeTrue())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &networkingv1.NetworkPolicy{}))).To(BeTrue())
		Expect(run.Spec.TimeoutSeconds).To(Equal(int64(600)))
		mutated := run.DeepCopy()
		mutated.Spec.Parameters[prNumberParam] = scalar("43")
		Expect(apierrors.IsInvalid(k8sClient.Update(ctx, mutated))).To(BeTrue())

		Expect(run.Status.Phase).To(Equal(api.RunPending))
		childKey := policyKey(run)
		Expect(metav1.IsControlledBy(job, run)).To(BeTrue())
		spec := job.Spec.Template.Spec
		Expect(spec.RestartPolicy).To(Equal(corev1.RestartPolicyNever))
		Expect(*spec.AutomountServiceAccountToken).To(BeFalse())
		Expect(spec.Volumes).NotTo(BeEmpty())
		c := spec.Containers[0]
		Expect(c.ReadinessProbe).To(BeNil())
		Expect(c.Ports).To(BeEmpty())
		Expect(c.Env[1].Value).To(Equal("org/project#42: Check tests"))
		Expect(c.Env[0].ValueFrom.SecretKeyRef.Key).To(Equal("token"))
		Expect(c.Args).To(Equal([]string{reviewCommand, "org/project", "42", "--strict=false"}))
		Expect(*c.SecurityContext.ReadOnlyRootFilesystem).To(BeTrue())

		workloads.NetworkPolicyEnabled = false
		step()
		Expect(run.Status.Reason).To(Equal("PolicyPending"))
		Expect(k8sClient.Get(ctx, childKey, job)).To(Succeed())
		Expect(*job.Spec.Suspend).To(BeTrue())
		workloads.NetworkPolicyEnabled = true
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		agent.Spec.Runtime.Image = "example.invalid/next:v2"
		agent.Spec.Security = nil
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		step()
		Expect(run.Status.Phase).To(Equal(api.RunRunning))
		policy := &networkingv1.NetworkPolicy{}
		Expect(k8sClient.Get(ctx, childKey, policy)).To(Succeed())
		Expect(metav1.IsControlledBy(policy, run)).To(BeTrue())
		Expect(policy.Spec.PodSelector.MatchLabels).To(Equal(runLabels(run)))
		Expect(k8sClient.Get(ctx, childKey, job)).To(Succeed())
		Expect(*job.Spec.Suspend).To(BeFalse())
		Expect(job.Spec.Template.Spec.Containers[0].Image).To(Equal(c.Image))

		job.Status.StartTime = new(metav1.Now())
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"},
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"},
		}
		Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())
		step()
		Expect(run.Status.Phase).To(Equal(api.RunFailed))
		Expect(k8sClient.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground))).To(Succeed())
		step()
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, childKey, job))).To(BeTrue())
	})
	It("keeps the original policy when the running Job's egress annotation is changed", func() {
		job := prepare()
		step()
		Expect(k8sClient.Get(ctx, policyKey(run), job)).To(Succeed())
		snapshot := runSnapshot{AgentUID: run.Status.AgentUID, Generation: run.Status.AgentGeneration}
		changed, err := json.Marshal(snapshot)
		Expect(err).NotTo(HaveOccurred())
		job.Annotations[snapshotKey] = string(changed)
		Expect(k8sClient.Update(ctx, job)).To(Succeed())
		step()
		Expect(run.Status.Reason).To(Equal("InvalidSnapshot"))
		Expect(k8sClient.Get(ctx, policyKey(run), job)).To(Succeed())
		Expect(job.DeletionTimestamp).NotTo(BeNil())
		Expect(k8sClient.Get(ctx, policyKey(run), &networkingv1.NetworkPolicy{})).To(Succeed())
	})

	It("rejects a malformed snapshot during recovery from an interrupted Job create", func() {
		job := prepare()
		run.Status.JobUID = ""
		Expect(k8sClient.Status().Update(ctx, run)).To(Succeed())
		delete(job.Annotations, snapshotKey)
		Expect(k8sClient.Update(ctx, job)).To(Succeed())
		step()
		Expect(run.Status.Reason).To(Equal("InvalidSnapshot"))
		Expect(run.Status.JobUID).To(Equal(job.UID))
		Expect(k8sClient.Get(ctx, policyKey(run), job)).To(Succeed())
		Expect(*job.Spec.Suspend).To(BeTrue())
		Expect(job.DeletionTimestamp).NotTo(BeNil())
	})

	It("never re-releases a suspended Job after an interrupted status write and policy failure", func() {
		job := prepare()
		// Release without persisting Running, as if the manager died after the patch.
		_, err := controller.startOrMonitor(ctx, run.DeepCopy(), job)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, policyKey(run), job)).To(Succeed())
		Expect(*job.Spec.Suspend).To(BeFalse())
		job.Spec.Suspend = new(true)
		Expect(k8sClient.Update(ctx, job)).To(Succeed())
		workloads.NetworkPolicyEnabled = false
		step()
		Expect(run.Status.Reason).To(Equal("JobSuspended"))
		workloads.NetworkPolicyEnabled = true
		step()
		Expect(run.Status.Phase).To(Equal(api.RunFailed))
		Expect(k8sClient.Get(ctx, policyKey(run), job)).To(Succeed())
		Expect(*job.Spec.Suspend).To(BeTrue())
		Expect(job.DeletionTimestamp).NotTo(BeNil())
	})

	It("drains the Job before dropping policies when a run is deleted during execution", func() {
		job := prepare()
		step()
		Expect(run.Status.Phase).To(Equal(api.RunRunning))
		Expect(k8sClient.Delete(ctx, run)).To(Succeed())
		step()
		Expect(run.Finalizers).To(ContainElement(runFinalizer))
		Expect(k8sClient.Get(ctx, policyKey(run), job)).To(Succeed())
		Expect(job.Finalizers).To(ContainElement(metav1.FinalizerDeleteDependents))
		Expect(k8sClient.Get(ctx, policyKey(run), &networkingv1.NetworkPolicy{})).To(Succeed())
		// Simulate the garbage collector observing that all Job Pods are gone.
		job.Finalizers = nil
		Expect(k8sClient.Update(ctx, job)).To(Succeed())
		key := client.ObjectKeyFromObject(run)
		_, err := controller.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, policyKey(run), &networkingv1.NetworkPolicy{}))).To(BeTrue())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &api.AgentRun{}))).To(BeTrue())
	})

	It("does not recreate a missing Job even if the run was still pending", func() {
		job := prepare()
		Expect(k8sClient.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground))).To(Succeed())
		step()
		Expect(run.Status.Reason).To(Equal("JobLost"))
		step()
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, policyKey(run), &batchv1.Job{}))).To(BeTrue())
	})

	It("gives preparation its own deadline independent of the Job active deadline", func() {
		run.Spec.TimeoutSeconds = 1
		job := prepare()
		Expect(*job.Spec.ActiveDeadlineSeconds).To(Equal(int64(1)))
		run.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
		workloads.NetworkPolicyEnabled = false
		_, err := controller.advance(ctx, run)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.Status.Reason).To(Equal("PolicyPending"))
		workloads.NetworkPolicyEnabled = true
		run.CreationTimestamp = metav1.NewTime(time.Now().Add(-preparationTimeout))
		_, err = controller.advance(ctx, run)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.Status.Reason).To(Equal("PreparationTimedOut"))
		Expect(k8sClient.Get(ctx, policyKey(run), job)).To(Succeed())
		Expect(*job.Spec.Suspend).To(BeTrue())
	})
})
