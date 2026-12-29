package controller

import (
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

var _ = Describe("Agent API", func() {
	It("rejects names that cannot be used for the Agent Service", func() {
		for _, name := range []string{"bad.name", "1agent", strings.Repeat("a", 64)} {
			a := &api.Agent{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: metav1.NamespaceDefault},
				Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "echo:v1"}},
			}
			Expect(errors.IsInvalid(k8sClient.Create(ctx, a))).To(BeTrue(), name)
		}
	})

	const (
		ephemeral     = "ephemeral"
		persistent    = "persistent"
		existingClaim = "existingClaim"
		sizeLimit     = "sizeLimit"
	)
	DescribeTable("validates workspace storage at admission", func(workspace map[string]any, valid bool) {
		// Use raw input so missing, malformed and numeric quantities reach the API server.
		a := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": api.SchemeGroupVersion.String(), "kind": "Agent",
			"metadata": map[string]any{"generateName": "workspace-", "namespace": metav1.NamespaceDefault},
			"spec":     map[string]any{"runtime": map[string]any{"image": "workspace:v1"}, "workspace": workspace},
		}}
		err := k8sClient.Create(ctx, a)
		if err == nil {
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		}
		if !valid {
			Expect(errors.IsInvalid(err)).To(BeTrue(), "expected an admission error, got %v", err)
			return
		}
		Expect(err).NotTo(HaveOccurred())
		got, found, err := unstructured.NestedMap(a.Object, "spec", "workspace")
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(got).To(Equal(workspace))
	},
		Entry("accepts disk scratch", map[string]any{ephemeral: map[string]any{sizeLimit: "5Gi"}}, true),
		Entry("accepts bytes", map[string]any{ephemeral: map[string]any{sizeLimit: int64(4096)}}, true),
		Entry("accepts a local claim name", map[string]any{persistent: map[string]any{existingClaim: "research.data"}}, true),
		Entry("rejects empty workspaces", map[string]any{}, false),
		Entry("rejects two sources", map[string]any{
			ephemeral: map[string]any{sizeLimit: "1Gi"}, persistent: map[string]any{existingClaim: "data"},
		}, false),
		Entry("rejects missing limits", map[string]any{ephemeral: map[string]any{}}, false),
		Entry("rejects zero", map[string]any{ephemeral: map[string]any{sizeLimit: "0"}}, false),
		Entry("rejects negative limits", map[string]any{ephemeral: map[string]any{sizeLimit: "-1Gi"}}, false),
		Entry("rejects invalid quantities", map[string]any{ephemeral: map[string]any{sizeLimit: "5GB"}}, false),
		Entry("rejects missing claims", map[string]any{persistent: map[string]any{}}, false),
		Entry("rejects named namespaces", map[string]any{persistent: map[string]any{existingClaim: "other/data"}}, false),
	)

	DescribeTable("validates runtime configuration", func(image string, port int32, valid bool) {
		ctx := context.Background()
		a := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "runtime-", Namespace: metav1.NamespaceDefault},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: image, Port: &port}},
		}
		err := k8sClient.Create(ctx, a)
		if !valid {
			Expect(errors.IsInvalid(err)).To(BeTrue(), "expected a validation error, got %v", err)
			return
		}
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		Expect(a.Spec.Runtime.Port).To(HaveValue(Equal(port)))
	},
		Entry("rejects an empty image", "", int32(8080), false),
		Entry("rejects explicit zero", "echo:v1", int32(0), false),
		Entry("accepts the first port", "echo:v1", int32(1), true),
		Entry("accepts the last port", "echo:v1", int32(65535), true),
		Entry("rejects ports above the limit", "echo:v1", int32(65536), false),
	)

	It("keeps desired state and controller observations independent", func() {
		ctx := context.Background()
		a := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "echo-", Namespace: metav1.NamespaceDefault},
			Spec: api.AgentSpec{
				Runtime: api.AgentRuntime{Image: "example.invalid/echo:v1"},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		Expect(a.Spec.Replicas).To(HaveValue(Equal(int32(1))))
		Expect(a.Spec.Runtime.Port).To(HaveValue(Equal(int32(8080))))
		Expect(a.Status.ReadyReplicas).To(BeNil())
		generation := a.Generation

		By("reporting zero ready Pods without changing the desired count")
		a.Status.ObservedGeneration = generation
		a.Status.ReadyReplicas = new(int32)
		a.Spec.Replicas = new(int32)
		Expect(k8sClient.Status().Update(ctx, a)).To(Succeed())
		Expect(a.Generation).To(Equal(generation))
		Expect(a.Spec.Replicas).To(HaveValue(Equal(int32(1))))
		Expect(a.Status.ReadyReplicas).To(HaveValue(BeZero()))

		By("scaling to zero without overwriting the previous observation")
		a.Spec.Replicas = new(int32)
		a.Status = api.AgentStatus{}
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Expect(a.Spec.Replicas).To(HaveValue(BeZero()))
		Expect(a.Generation).To(Equal(generation + 1))
		Expect(a.Status.ObservedGeneration).To(Equal(generation))
		Expect(a.Status.ReadyReplicas).To(HaveValue(BeZero()))

		By("rejecting negative readiness counts")
		negative := int32(-1)
		a.Status.ReadyReplicas = &negative
		Expect(errors.IsInvalid(k8sClient.Status().Update(ctx, a))).To(BeTrue())
	})
})
