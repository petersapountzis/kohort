package controller

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metrics "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

var _ = Describe("SecurityProfile", func() {
	It("validates references and shares inline security validation", func() {
		agent := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: metav1.NamespaceDefault, GenerateName: "ref-"},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "example.invalid/profile:v1"}},
		}
		for _, name := range []string{"", "other/profile", "BadName"} {
			agent.Spec.SecurityProfileRef = &api.SecurityProfileReference{Name: name}
			Expect(apierrors.IsInvalid(k8sClient.Create(ctx, agent))).To(BeTrue())
		}
		agent.Spec.SecurityProfileRef.Name = "restricted"
		agent.Spec.Security = &api.SecuritySpec{}
		Expect(apierrors.IsInvalid(k8sClient.Create(ctx, agent))).To(BeTrue())
		profile := &api.SecurityProfile{ObjectMeta: agent.ObjectMeta, Spec: api.SecuritySpec{RunAsUser: new(int64(0))}}
		Expect(apierrors.IsInvalid(k8sClient.Create(ctx, profile))).To(BeTrue())
		profile.Spec = api.SecuritySpec{Egress: &api.EgressSpec{Mode: api.EgressAllowList}}
		Expect(apierrors.IsInvalid(k8sClient.Create(ctx, profile))).To(BeTrue())
	})

	It("reconciles all consumers on profile creation, edits, deletion and recreation", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "profiles-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, ns)).To(Succeed()) })
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:  k8sClient.Scheme(),
			Metrics: metrics.Options{BindAddress: "0"},
			Cache:   cache.Options{DefaultNamespaces: map[string]cache.Config{ns.Name: {}}},
		})
		Expect(err).NotTo(HaveOccurred())
		r := &AgentReconciler{Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Scheme: mgr.GetScheme(), NetworkPolicyEnabled: true}
		Expect(r.SetupWithManager(mgr)).To(Succeed())
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- mgr.Start(runCtx) }()
		DeferCleanup(func() { stop(); Eventually(done, 10*time.Second).Should(Receive(BeNil())) })

		ref := api.SecurityProfileReference{Name: "shared"}
		keys := []client.ObjectKey{{Namespace: ns.Name, Name: "first"}, {Namespace: ns.Name, Name: "second"}}
		for _, key := range keys {
			agent := &api.Agent{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
				Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "example.invalid/profile:v1"}, SecurityProfileRef: &ref},
			}
			Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		}
		check := func(uid int64, replicas int32) {
			GinkgoHelper()
			Eventually(func(g Gomega) {
				for _, key := range keys {
					a := &api.Agent{}
					g.Expect(k8sClient.Get(ctx, key, a)).To(Succeed())
					g.Expect(a.Spec.Security).To(BeNil())
					g.Expect(a.Spec.SecurityProfileRef).To(Equal(&ref))
					if replicas == 0 {
						ready := meta.FindStatusCondition(a.Status.Conditions, api.ConditionReady)
						g.Expect(ready).NotTo(BeNil())
						g.Expect(ready.Reason).To(Equal("SecurityProfileUnavailable"))
					}
					d := &appsv1.Deployment{}
					err := k8sClient.Get(ctx, key, d)
					if uid == 0 {
						g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
						continue
					}
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(d.Spec.Replicas).To(HaveValue(Equal(replicas)))
					g.Expect(d.Spec.Template.Spec.Containers[0].SecurityContext.RunAsUser).To(HaveValue(Equal(uid)))
					p := &networkingv1.NetworkPolicy{}
					g.Expect(k8sClient.Get(ctx, key, p)).To(Succeed())
					g.Expect(p.Spec.PolicyTypes).To(ConsistOf(networkingv1.PolicyTypeEgress))
					g.Expect(p.Spec.Egress).To(BeEmpty())
				}
			}, 15*time.Second, 100*time.Millisecond).Should(Succeed())
		}
		check(0, 0)
		profile := &api.SecurityProfile{
			ObjectMeta: metav1.ObjectMeta{Name: ref.Name, Namespace: ns.Name},
			Spec:       api.SecuritySpec{RunAsUser: new(int64(1000)), Egress: &api.EgressSpec{Mode: api.EgressDenyAll}},
		}
		Expect(k8sClient.Create(ctx, profile)).To(Succeed())
		Expect(profile.Spec.ReadOnlyRootFilesystem).To(HaveValue(BeTrue()))
		check(1000, 1)
		profile.Spec.RunAsUser = new(int64(1001))
		Expect(k8sClient.Update(ctx, profile)).To(Succeed())
		check(1001, 1)
		Expect(k8sClient.Delete(ctx, profile)).To(Succeed())
		check(1001, 0)
		profile.ObjectMeta = metav1.ObjectMeta{Name: ref.Name, Namespace: ns.Name}
		Expect(k8sClient.Create(ctx, profile)).To(Succeed())
		check(1001, 1)
	})
})
