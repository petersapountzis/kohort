package controller

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	sandboxv1 "sigs.k8s.io/agent-sandbox/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metrics "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

func testRuntimeClass() string {
	GinkgoHelper()
	class := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{GenerateName: "test-kata-"}, Handler: "kata"}
	Expect(k8sClient.Create(ctx, class)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, class))).To(Succeed()) })
	return class.Name
}

func startSandboxAgents(namespace string) {
	GinkgoHelper()
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		// Each spec owns a separate manager with the same controller name.
		Controller: config.Controller{SkipNameValidation: new(true)},
		Scheme:     k8sClient.Scheme(), Metrics: metrics.Options{BindAddress: "0"},
		Cache: cache.Options{DefaultNamespaces: map[string]cache.Config{namespace: {}}},
	})
	Expect(err).NotTo(HaveOccurred())
	r := &AgentReconciler{Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Scheme: mgr.GetScheme(), NetworkPolicyEnabled: true}
	Expect(r.SetupWithManager(mgr)).To(Succeed())
	Expect(r.sandboxAvailable).To(BeTrue())
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mgr.Start(runCtx) }()
	DeferCleanup(func() { stop(); Eventually(done, 10*time.Second).Should(Receive(BeNil())) })
}

func reportSandbox(box *sandboxv1.Sandbox, kind sandboxv1.ConditionType, reason string) {
	GinkgoHelper()
	meta.SetStatusCondition(&box.Status.Conditions, metav1.Condition{
		Type: string(kind), Status: metav1.ConditionTrue, ObservedGeneration: box.Generation, Reason: reason, Message: reason,
	})
	Expect(k8sClient.Status().Update(ctx, box)).To(Succeed())
}

var _ = Describe("Sandbox Services", func() {
	var a *api.Agent
	var key client.ObjectKey
	BeforeEach(func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "sandboxes-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, ns)).To(Succeed()) })
		key = client.ObjectKey{Namespace: ns.Name, Name: "coder"}
		a = &api.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns.Name, Name: key.Name},
			Spec: api.AgentSpec{
				Runtime:          api.AgentRuntime{Image: "example.invalid/coder:v1"},
				Sandbox:          &api.SandboxSpec{RuntimeClassName: testRuntimeClass()},
				Workspace:        &api.AgentWorkspace{Enabled: new(false)},
				PersistentMounts: []api.PersistentMount{{MountPath: workspaceMountPath, ClaimName: "projects"}},
				Security:         &api.SecuritySpec{Egress: &api.EgressSpec{Mode: api.EgressDenyAll}},
			},
		}
	})
	boxes := func(g Gomega, count int) []sandboxv1.Sandbox {
		GinkgoHelper()
		list := &sandboxv1.SandboxList{}
		g.Expect(k8sClient.List(ctx, list, client.InNamespace(key.Namespace))).To(Succeed())
		g.Expect(list.Items).To(HaveLen(count))
		return list.Items
	}
	wait := func(f func(Gomega)) {
		GinkgoHelper()
		Eventually(f, 10*time.Second, 50*time.Millisecond).Should(Succeed())
	}
	patchAgent := func(change func(*api.AgentSpec)) {
		GinkgoHelper()
		Expect(k8sClient.Get(ctx, key, a)).To(Succeed())
		patch := client.MergeFrom(a.DeepCopy())
		change(&a.Spec)
		Expect(k8sClient.Patch(ctx, a, patch)).To(Succeed())
	}
	It("blocks a requested sandbox when its API is absent", func() {
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		r := &AgentReconciler{Client: k8sClient, APIReader: k8sClient, Scheme: k8sClient.Scheme(), NetworkPolicyEnabled: true}
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).To(MatchError(ContainSubstring("install agents.x-k8s.io")))
		Expect(k8sClient.Get(ctx, key, a)).To(Succeed())
		Expect(meta.FindStatusCondition(a.Status.Conditions, api.ConditionReady).Reason).To(Equal("SandboxUnavailable"))
		Expect(meta.IsStatusConditionFalse(a.Status.Conditions, api.ConditionAvailable)).To(BeTrue())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &appsv1.Deployment{}))).To(BeTrue())
	})

	It("withdraws and restores registration when the referenced RuntimeClass changes", func() {
		startSandboxAgents(key.Namespace)
		a.Spec.Execution.Mode = api.ExecutionOnDemand
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		generation := a.Generation
		expectRegistration := func(available bool) {
			GinkgoHelper()
			wait(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, key, a)).To(Succeed())
				g.Expect(a.Generation).To(Equal(generation))
				g.Expect(a.Status.ObservedGeneration).To(Equal(generation))
				g.Expect(meta.IsStatusConditionTrue(a.Status.Conditions, api.ConditionAvailable)).To(Equal(available))
				boxes(g, 0)
			})
		}
		expectRegistration(true)
		class := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: a.Spec.Sandbox.RuntimeClassName}, Handler: "kata"}
		Expect(k8sClient.Delete(ctx, class)).To(Succeed())
		expectRegistration(false)
		Expect(k8sClient.Create(ctx, class)).To(Succeed())
		expectRegistration(true)
	})

	It("drains a Service Sandbox when its selected file paths conflict", func() {
		a.Spec.Runtime.Files = []api.FileMount{mixedMount("username", testTokenFile)}
		startSandboxAgents(key.Namespace)
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		wait(func(g Gomega) {
			box := boxes(g, 1)[0]
			g.Expect(box.Spec.PodTemplate.Spec.Volumes[1].Projected.Sources[1].Secret.Items).To(HaveLen(1))
		})
		patchAgent(func(spec *api.AgentSpec) {
			spec.Runtime.Files = []api.FileMount{mixedMount(testTokenFile, testTokenFile)}
		})
		wait(func(g Gomega) {
			box := boxes(g, 1)[0]
			g.Expect(box.DeletionTimestamp).NotTo(BeNil())
			g.Expect(box.Finalizers).To(ContainElement(metav1.FinalizerDeleteDependents))
			g.Expect(k8sClient.Get(ctx, key, a)).To(Succeed())
			g.Expect(meta.IsStatusConditionFalse(a.Status.Conditions, api.ConditionReady)).To(BeTrue())
		})
	})

	It("maps each ready replica to the shared Service and pauses Pods at zero", func() {
		startSandboxAgents(key.Namespace)
		a.Spec.Replicas = new(int32(2))
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		var children []sandboxv1.Sandbox
		wait(func(g Gomega) { children = boxes(g, 2) })
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &appsv1.Deployment{}))).To(BeTrue())
		svc, policy := &corev1.Service{}, &networkingv1.NetworkPolicy{}
		Expect(k8sClient.Get(ctx, key, svc)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, policy)).To(Succeed())
		for i := range children {
			box := &children[i]
			Expect(metav1.IsControlledBy(box, a)).To(BeTrue())
			Expect(box.Spec.Service).To(HaveValue(BeFalse()))
			Expect(box.Spec.PodTemplate.ObjectMeta.Labels).To(Equal(svc.Spec.Selector))
			Expect(box.Spec.PodTemplate.ObjectMeta.Labels).To(Equal(policy.Spec.PodSelector.MatchLabels))
			pod := box.Spec.PodTemplate.Spec
			Expect(pod.RuntimeClassName).To(HaveValue(Equal(a.Spec.Sandbox.RuntimeClassName)))
			Expect(pod.Containers).To(HaveLen(1))
			Expect(pod.Containers[0].Image).To(Equal(a.Spec.Runtime.Image))
			Expect(pod.Containers[0].ReadinessProbe).NotTo(BeNil())
			Expect(pod.Containers[0].VolumeMounts[0].MountPath).To(Equal(workspaceMountPath))
			Expect(pod.Volumes[0].PersistentVolumeClaim.ClaimName).To(Equal("projects"))
			Expect(pod.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
			reportSandbox(box, sandboxv1.SandboxConditionReady, sandboxv1.SandboxReasonDependenciesReady)
		}
		wait(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, key, a)).To(Succeed())
			g.Expect(a.Status.ReadyReplicas).To(HaveValue(Equal(int32(2))))
			g.Expect(meta.IsStatusConditionTrue(a.Status.Conditions, api.ConditionSandboxReady)).To(BeTrue())
			g.Expect(meta.IsStatusConditionTrue(a.Status.Conditions, api.ConditionAvailable)).To(BeTrue())
			g.Expect(meta.FindStatusCondition(a.Status.Conditions, api.ConditionDeploymentReady)).To(BeNil())
		})
		patchAgent(func(spec *api.AgentSpec) { spec.Replicas = new(int32(0)) })
		wait(func(g Gomega) {
			children = boxes(g, 2)
			for i := range children {
				g.Expect(children[i].Spec.OperatingMode).To(Equal(sandboxv1.SandboxOperatingModeSuspended))
			}
		})
		for i := range children {
			reportSandbox(&children[i], sandboxv1.SandboxConditionSuspended, sandboxv1.SandboxReasonSuspendedPodTerminated)
		}
		wait(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, key, a)).To(Succeed())
			g.Expect(meta.FindStatusCondition(a.Status.Conditions, api.ConditionReady).Reason).To(Equal("ScaledToZero"))
			g.Expect(meta.IsStatusConditionTrue(a.Status.Conditions, api.ConditionAvailable)).To(BeFalse())
		})
		patchAgent(func(spec *api.AgentSpec) { spec.Replicas = new(int32(2)) })
		wait(func(g Gomega) {
			for _, item := range boxes(g, 2) {
				g.Expect(item.Spec.OperatingMode).To(Equal(sandboxv1.SandboxOperatingModeRunning))
				g.Expect(item.UID).To(BeElementOf(children[0].UID, children[1].UID))
			}
			g.Expect(k8sClient.Get(ctx, key, a)).To(Succeed())
			g.Expect(meta.IsStatusConditionTrue(a.Status.Conditions, api.ConditionAvailable)).To(BeFalse())
		})
	})

	It("blocks a missing class, replaces stale templates and drains before switching back", func() {
		startSandboxAgents(key.Namespace)
		runtimeClass := a.Spec.Sandbox.RuntimeClassName
		a.Spec.Sandbox.RuntimeClassName = "no-runtime"
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		wait(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, key, a)).To(Succeed())
			g.Expect(meta.IsStatusConditionFalse(a.Status.Conditions, api.ConditionReady)).To(BeTrue())
			g.Expect(meta.FindStatusCondition(a.Status.Conditions, api.ConditionReady).Message).To(ContainSubstring("no-runtime"))
			g.Expect(meta.IsStatusConditionFalse(a.Status.Conditions, api.ConditionAvailable)).To(BeTrue())
			boxes(g, 0)
		})
		patchAgent(func(spec *api.AgentSpec) { spec.Sandbox.RuntimeClassName = runtimeClass })
		var original sandboxv1.Sandbox
		wait(func(g Gomega) { original = boxes(g, 1)[0] })
		// Simulate the garbage collector only after checking foreground deletion.
		finishDrain := func() {
			GinkgoHelper()
			var old sandboxv1.Sandbox
			wait(func(g Gomega) {
				old = boxes(g, 1)[0]
				g.Expect(old.DeletionTimestamp).NotTo(BeNil())
				g.Expect(old.Finalizers).To(ContainElement(metav1.FinalizerDeleteDependents))
				g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &appsv1.Deployment{}))).To(BeTrue())
			})
			Expect(k8sClient.Get(ctx, key, &networkingv1.NetworkPolicy{})).To(Succeed())
			old.Finalizers = nil
			Expect(k8sClient.Update(ctx, &old)).To(Succeed())
		}
		patchAgent(func(spec *api.AgentSpec) { spec.Runtime.Image = "example.invalid/coder:v2" })
		finishDrain()
		wait(func(g Gomega) {
			replacement := boxes(g, 1)[0]
			g.Expect(replacement.UID).NotTo(Equal(original.UID))
			g.Expect(replacement.Spec.PodTemplate.Spec.Containers[0].Image).To(Equal(a.Spec.Runtime.Image))
		})
		patchAgent(func(spec *api.AgentSpec) {
			spec.Sandbox = nil
			spec.Security = nil
		})
		finishDrain()
		wait(func(g Gomega) {
			boxes(g, 0)
			g.Expect(k8sClient.Get(ctx, key, &appsv1.Deployment{})).To(Succeed())
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &networkingv1.NetworkPolicy{}))).To(BeTrue())
		})

		// Switching in the other direction must preserve the Deployment's
		// restrictions until the old Pods have left, too.
		patchAgent(func(spec *api.AgentSpec) {
			spec.Security = &api.SecuritySpec{Egress: &api.EgressSpec{Mode: api.EgressDenyAll}}
		})
		wait(func(g Gomega) { g.Expect(k8sClient.Get(ctx, key, &networkingv1.NetworkPolicy{})).To(Succeed()) })
		patchAgent(func(spec *api.AgentSpec) {
			spec.Security = nil
			spec.Sandbox = &api.SandboxSpec{RuntimeClassName: runtimeClass}
		})
		var previous appsv1.Deployment
		wait(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, key, &previous)).To(Succeed())
			g.Expect(previous.DeletionTimestamp).NotTo(BeNil())
			g.Expect(k8sClient.Get(ctx, key, &networkingv1.NetworkPolicy{})).To(Succeed())
			boxes(g, 0)
		})
		previous.Finalizers = nil
		Expect(k8sClient.Update(ctx, &previous)).To(Succeed())
		wait(func(g Gomega) {
			boxes(g, 1)
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &networkingv1.NetworkPolicy{}))).To(BeTrue())
		})
	})

	It("drains owned Pods when security becomes unavailable and leaves unrelated Sandboxes alone", func() {
		startSandboxAgents(key.Namespace)
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		var child sandboxv1.Sandbox
		wait(func(g Gomega) { child = boxes(g, 1)[0] })
		other := &sandboxv1.Sandbox{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: "unrelated", Labels: child.Labels}, Spec: child.Spec}
		Expect(k8sClient.Create(ctx, other)).To(Succeed())
		patchAgent(func(spec *api.AgentSpec) {
			spec.Security = nil
			spec.SecurityProfileRef = &api.SecurityProfileReference{Name: "missing"}
		})
		wait(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(&child), &child)).To(Succeed())
			g.Expect(child.DeletionTimestamp).NotTo(BeNil())
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(other), other)).To(Succeed())
			g.Expect(other.DeletionTimestamp).To(BeNil())
		})
	})
})
