package controller

import (
	"context"
	"fmt"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metrics "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

var _ = Describe("AgentCard controller", func() {
	It("follows a referenced Agent and its Service through the canonical card name", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "cards-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, ns)).To(Succeed()) })

		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:  k8sClient.Scheme(),
			Metrics: metrics.Options{BindAddress: "0"},
			Cache:   cache.Options{DefaultNamespaces: map[string]cache.Config{ns.Name: {}}},
		})
		Expect(err).NotTo(HaveOccurred())
		r := &AgentCardReconciler{Client: mgr.GetClient()}
		Expect(r.SetupWithManager(mgr)).To(Succeed())
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- mgr.Start(runCtx) }()
		DeferCleanup(func() { stop(); Eventually(done, 10*time.Second).Should(Receive(BeNil())) })

		agent := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "counter", Namespace: ns.Name},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "example.invalid/counter:v1"}},
		}
		card := &api.AgentCard{
			ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: ns.Name},
			Spec: api.AgentCardSpec{
				AgentRef: api.AgentReference{Name: agent.Name}, CardDefinition: api.CardDefinition{Description: "Analyze a text document.", Version: "1",
					Skills:            []api.AgentSkill{{ID: "word-count", Name: "Count words"}},
					DefaultInputModes: []string{"text/plain"}, DefaultOutputModes: []string{"text/plain"},
					SupportedInterfaces: []api.AgentInterfaceSpec{
						{ProtocolBinding: a2a.TransportProtocolJSONRPC, ProtocolVersion: a2a.Version, Path: "/a2a"},
						{ProtocolBinding: a2a.TransportProtocolHTTPJSON, ProtocolVersion: a2a.Version, Path: "/v1"},
					}},
			},
		}
		Expect(k8sClient.Create(ctx, card)).To(Succeed())
		key := client.ObjectKeyFromObject(card)
		expected := card.DeepCopy().Spec
		checkCard := func(status metav1.ConditionStatus, reason string, endpoints ...a2a.AgentInterface) {
			GinkgoHelper()
			Eventually(func(g Gomega) {
				current := &api.AgentCard{}
				g.Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
				g.Expect(current.Spec).To(Equal(expected))
				g.Expect(current.Status.SupportedInterfaces).To(Equal(endpoints))
				condition := meta.FindStatusCondition(current.Status.Conditions, api.ConditionAvailable)
				g.Expect(condition).NotTo(BeNil())
				g.Expect(condition.Status).To(Equal(status))
				g.Expect(condition.Reason).To(Equal(reason))
				g.Expect(condition.ObservedGeneration).To(Equal(current.Generation))
			}, 8*time.Second, 50*time.Millisecond).Should(Succeed())
		}

		checkCard(metav1.ConditionFalse, "AgentNotFound")
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		checkCard(metav1.ConditionFalse, "ServiceNotFound")

		workload := AgentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		svc, err := workload.reconcileService(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		base := fmt.Sprintf("http://%s.%s.svc.cluster.local", agent.Name, ns.Name)
		endpoints := []a2a.AgentInterface{
			*a2a.NewAgentInterface(base+"/a2a", a2a.TransportProtocolJSONRPC),
			*a2a.NewAgentInterface(base+"/v1", a2a.TransportProtocolHTTPJSON),
		}
		const pending = "AgentStatusPending"
		const paused = "ZeroDesiredReplicas"
		checkCard(metav1.ConditionUnknown, pending, endpoints...)

		setAvailability := func(status metav1.ConditionStatus, reason string) {
			GinkgoHelper()
			meta.SetStatusCondition(&agent.Status.Conditions, metav1.Condition{
				Type: api.ConditionAvailable, Status: status, Reason: reason, ObservedGeneration: agent.Generation,
			})
			Expect(k8sClient.Status().Update(ctx, agent)).To(Succeed())
			checkCard(status, reason, endpoints...)
		}
		setAvailability(metav1.ConditionTrue, "ReplicasAvailable")

		By("keeping the Service URL when scaling to zero without trusting the previous generation")
		agent.Spec.Replicas = new(int32(0))
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		checkCard(metav1.ConditionUnknown, pending, endpoints...)
		setAvailability(metav1.ConditionFalse, paused)

		By("dropping URLs for drifted or unrelated Services")
		original := svc.DeepCopy()
		svc.Spec.Selector = map[string]string{"wrong": "target"}
		Expect(k8sClient.Update(ctx, svc)).To(Succeed())
		checkCard(metav1.ConditionFalse, "ServiceUnavailable")
		svc.Spec.Selector = original.Spec.Selector
		Expect(k8sClient.Update(ctx, svc)).To(Succeed())
		checkCard(metav1.ConditionFalse, paused, endpoints...)

		svc.OwnerReferences = nil
		Expect(k8sClient.Update(ctx, svc)).To(Succeed())
		checkCard(metav1.ConditionFalse, "ServiceUnavailable")
		svc.OwnerReferences = original.OwnerReferences
		Expect(k8sClient.Update(ctx, svc)).To(Succeed())
		checkCard(metav1.ConditionFalse, paused, endpoints...)
		Expect(k8sClient.Delete(ctx, svc)).To(Succeed())
		checkCard(metav1.ConditionFalse, "ServiceNotFound")

		By("removing obsolete addresses on Agent deletion and leaving the card intact")
		_, err = workload.reconcileService(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		checkCard(metav1.ConditionFalse, paused, endpoints...)
		Expect(k8sClient.Delete(ctx, agent)).To(Succeed())
		checkCard(metav1.ConditionFalse, "AgentNotFound")
	})
})
