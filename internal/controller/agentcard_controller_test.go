package controller

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metrics "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

var _ = Describe("AgentCard controller", func() {
	const pending = "AgentStatusPending"
	const protocol = "A2A"
	const plainText = "text/plain"
	reviewSkill := api.AgentSkill{ID: "review-pr", Name: "Review"}
	var agent *api.Agent
	var key client.ObjectKey
	var workload *AgentReconciler
	BeforeEach(func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "cards-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, ns)).To(Succeed()) })
		agent = &api.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "reviewer", Namespace: ns.Name},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "example.invalid/reviewer:v1"}},
		}
		key = client.ObjectKeyFromObject(agent)
		workload = &AgentReconciler{Client: k8sClient, APIReader: k8sClient, Scheme: k8sClient.Scheme()}
	})

	startController := func(r *AgentCardReconciler) {
		GinkgoHelper()
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:     k8sClient.Scheme(),
			Metrics:    metrics.Options{BindAddress: "0"},
			Cache:      cache.Options{DefaultNamespaces: map[string]cache.Config{key.Namespace: {}}},
			Controller: config.Controller{SkipNameValidation: new(true)},
		})
		Expect(err).NotTo(HaveOccurred())
		r.Client = mgr.GetClient()
		Expect(r.SetupWithManager(mgr)).To(Succeed())
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- mgr.Start(runCtx) }()
		DeferCleanup(func() { stop(); Eventually(done, 10*time.Second).Should(Receive(BeNil())) })
	}

	checkCard := func(definition api.CardDefinition, status metav1.ConditionStatus, reason string, endpoints ...a2a.AgentInterface) *api.AgentCard {
		GinkgoHelper()
		var current *api.AgentCard
		Eventually(func(g Gomega) {
			current = &api.AgentCard{}
			g.Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
			g.Expect(metav1.IsControlledBy(current, agent)).To(BeTrue())
			g.Expect(current.Spec).To(Equal(api.AgentCardSpec{
				AgentRef: api.AgentReference{Name: agent.Name}, CardDefinition: definition, Parameters: agent.Spec.Parameters,
			}))
			g.Expect(current.Status.ExecutionMode).To(Equal(agent.Spec.Execution.Mode))
			g.Expect(current.Status.SupportedInterfaces).To(Equal(endpoints))
			condition := meta.FindStatusCondition(current.Status.Conditions, api.ConditionAvailable)
			g.Expect(condition).NotTo(BeNil())
			g.Expect(condition.Status).To(Equal(status))
			g.Expect(condition.Reason).To(Equal(reason))
			g.Expect(condition.ObservedGeneration).To(Equal(current.Generation))
		}, 8*time.Second, 50*time.Millisecond).Should(Succeed())
		return current
	}

	It("publishes OnDemand parameters without a Service, repairs the card and honors opt-out", func() {
		startController(&AgentCardReconciler{})
		agent.Spec.Execution.Mode = api.ExecutionOnDemand
		agent.Spec.Parameters = []api.Parameter{{Name: "pullRequest", Type: "integer", Required: true}}
		agent.Spec.Runtime.Args = []string{"--pr", "${pullRequest}"}
		agent.Spec.Discovery = &api.DiscoverySpec{Static: &api.CardDefinition{
			Description: "Review a pull request.", Skills: []api.AgentSkill{reviewSkill},
		}}
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		_, err := workload.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		card := checkCard(*agent.Spec.Discovery.Static, metav1.ConditionTrue, "Registered")
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &corev1.Service{}))).To(BeTrue())

		By("refreshing the public contract when the Agent changes")
		agent.Spec.Parameters[0].Description = "Pull request number"
		agent.Spec.Discovery.Static.Description = "Review changes."
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		refreshed := checkCard(*agent.Spec.Discovery.Static, metav1.ConditionUnknown, pending)
		Expect(refreshed.UID).To(Equal(card.UID))

		By("recreating a deleted card from the Agent")
		Expect(k8sClient.Delete(ctx, refreshed)).To(Succeed())
		repaired := checkCard(*agent.Spec.Discovery.Static, metav1.ConditionUnknown, pending)
		Expect(repaired.UID).NotTo(Equal(card.UID))

		agent.Spec.Discovery = nil
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, key, &api.AgentCard{}))
		}, 8*time.Second).Should(BeTrue())
	})

	It("withdraws a static card when switching to a runtime with no response yet", func() {
		startController(&AgentCardReconciler{})
		agent.Spec.Discovery = &api.DiscoverySpec{Static: &api.CardDefinition{
			Description: "Static", Skills: []api.AgentSkill{{ID: "static", Name: "Static"}},
		}}
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		checkCard(*agent.Spec.Discovery.Static, metav1.ConditionFalse, "ServiceUnavailable")
		agent.Spec.Discovery = &api.DiscoverySpec{Protocol: protocol}
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		Eventually(func() bool { return apierrors.IsNotFound(k8sClient.Get(ctx, key, &api.AgentCard{})) }, 8*time.Second).Should(BeTrue())
	})
	It("never adopts or removes a foreign card with the same name", func() {
		card := &api.AgentCard{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: api.AgentCardSpec{AgentRef: api.AgentReference{Name: key.Name}, CardDefinition: api.CardDefinition{
				Description: "Unmanaged", Skills: []api.AgentSkill{{ID: "external", Name: "External"}},
			}},
		}
		Expect(k8sClient.Create(ctx, card)).To(Succeed())
		agent.Spec.Discovery = &api.DiscoverySpec{Protocol: protocol}
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		r := AgentCardReconciler{Client: k8sClient}
		req := ctrl.Request{NamespacedName: key}
		_, err := r.Reconcile(ctx, req)
		Expect(err).To(MatchError(ContainSubstring("ownership")))
		agent.Spec.Discovery = nil
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		var current api.AgentCard
		Expect(k8sClient.Get(ctx, key, &current)).To(Succeed())
		Expect(current.ResourceVersion).To(Equal(card.ResourceVersion))
	})

	It("refreshes A2A from a managed Service and retains known skills while paused", func() {
		definition := api.CardDefinition{
			Description: "Review code.", Version: "1", Skills: []api.AgentSkill{reviewSkill},
			DefaultInputModes: []string{plainText}, DefaultOutputModes: []string{plainText},
			SupportedInterfaces: []api.AgentInterfaceSpec{{ProtocolBinding: a2a.TransportProtocolJSONRPC, ProtocolVersion: a2a.Version, Path: "/a2a"}},
		}
		var unavailable atomic.Bool
		startController(&AgentCardReconciler{fetch: func(context.Context, *corev1.Service) (*api.CardDefinition, error) {
			if unavailable.Load() {
				return nil, errors.New("runtime unavailable")
			}
			return definition.DeepCopy(), nil
		}})
		agent.Spec.Discovery = &api.DiscoverySpec{Protocol: protocol}
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		setAvailability := func(status metav1.ConditionStatus, reason string) {
			GinkgoHelper()
			meta.SetStatusCondition(&agent.Status.Conditions, metav1.Condition{
				Type: api.ConditionAvailable, Status: status, Reason: reason, ObservedGeneration: agent.Generation,
			})
			Expect(k8sClient.Status().Update(ctx, agent)).To(Succeed())
		}
		const available = "ReplicasAvailable"
		setAvailability(metav1.ConditionTrue, available)
		svc, err := workload.reconcileService(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		url := fmt.Sprintf("http://%s.%s.svc.cluster.local/a2a", agent.Name, agent.Namespace)
		endpoint := *a2a.NewAgentInterface(url, a2a.TransportProtocolJSONRPC)
		checkCard(definition, metav1.ConditionTrue, available, endpoint)

		By("keeping the last known skills on a failed refresh")
		unavailable.Store(true)
		svc.Annotations = map[string]string{"refresh": "now"}
		Expect(k8sClient.Update(ctx, svc)).To(Succeed())
		checkCard(definition, metav1.ConditionFalse, "DiscoveryFailed", endpoint)

		By("keeping the Service URL at zero replicas without trusting stale availability")
		agent.Spec.Replicas = new(int32(0))
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		checkCard(definition, metav1.ConditionUnknown, pending, endpoint)
		const paused = "ZeroDesiredReplicas"
		setAvailability(metav1.ConditionFalse, paused)
		checkCard(definition, metav1.ConditionFalse, paused, endpoint)

		By("dropping URLs for drifted or unrelated Services")
		original := svc.DeepCopy()
		svc.Spec.Selector = map[string]string{"wrong": "target"}
		Expect(k8sClient.Update(ctx, svc)).To(Succeed())
		checkCard(definition, metav1.ConditionFalse, "ServiceUnavailable")
		svc.Spec.Selector = original.Spec.Selector
		Expect(k8sClient.Update(ctx, svc)).To(Succeed())
		checkCard(definition, metav1.ConditionFalse, paused, endpoint)
		svc.OwnerReferences = nil
		Expect(k8sClient.Update(ctx, svc)).To(Succeed())
		checkCard(definition, metav1.ConditionFalse, "ServiceUnavailable")
	})
})
