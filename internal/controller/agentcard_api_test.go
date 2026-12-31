package controller

import (
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

var _ = Describe("AgentCard API", func() {
	var card *api.AgentCard

	BeforeEach(func() {
		card = &api.AgentCard{
			ObjectMeta: metav1.ObjectMeta{Name: "text-stats", Namespace: metav1.NamespaceDefault},
			Spec: api.AgentCardSpec{
				AgentRef: api.AgentReference{Name: "text-stats"},
				CardDefinition: api.CardDefinition{Description: "Measure a text document.",
					Skills: []api.AgentSkill{
						{ID: "count", Name: "Count words", Tags: []string{"text", "words"}},
						{ID: "length", Name: "Count characters"},
					}},
			},
		}
	})

	It("lists a static card for a paused Agent without runtime discovery", func() {
		agent := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "paused-", Namespace: card.Namespace},
			Spec: api.AgentSpec{
				Runtime:  api.AgentRuntime{Image: "example.invalid/text-stats:v1"},
				Replicas: new(int32(0)),
			},
		}
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, agent)).To(Succeed()) })
		card.Name = agent.Name
		card.Spec.AgentRef.Name = agent.Name
		want := card.DeepCopy().Spec
		Expect(k8sClient.Create(ctx, card)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, card)).To(Succeed()) })

		var cards api.AgentCardList
		Expect(k8sClient.List(ctx, &cards, client.InNamespace(agent.Namespace))).To(Succeed())
		Expect(cards.Items).To(ContainElement(HaveField("Spec", Equal(want))))
	})

	Context("with A2A interfaces", func() {
		BeforeEach(func() {
			card.TypeMeta = metav1.TypeMeta{APIVersion: api.SchemeGroupVersion.String(), Kind: "AgentCard"}
			card.Spec.Version = "1.0.0"
			card.Spec.DefaultInputModes = []string{"text/plain"}
			card.Spec.DefaultOutputModes = []string{"application/json"}
			card.Spec.SupportedInterfaces = []api.AgentInterfaceSpec{{ProtocolBinding: a2a.TransportProtocolJSONRPC, ProtocolVersion: a2a.Version, Path: "/"}}
		})

		It("admits the text-stats example and separates resolved URLs from user input", func() {
			endpoint := a2a.NewAgentInterface("http://text-stats.default.svc.cluster.local/", a2a.TransportProtocolJSONRPC)
			card.Status.SupportedInterfaces = []a2a.AgentInterface{*endpoint}
			Expect(k8sClient.Create(ctx, card)).To(Succeed())
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, card)).To(Succeed()) })
			Expect(card.Status.SupportedInterfaces).To(BeEmpty())
			Expect(card.Spec.SupportedInterfaces).To(ConsistOf(api.AgentInterfaceSpec{
				ProtocolBinding: endpoint.ProtocolBinding, ProtocolVersion: a2a.Version, Path: "/",
			}))

			generation := card.Generation
			card.Status.SupportedInterfaces = []a2a.AgentInterface{*endpoint}
			Expect(k8sClient.Status().Update(ctx, card)).To(Succeed())
			Expect(card.Status.SupportedInterfaces).To(Equal([]a2a.AgentInterface{*endpoint}))
			Expect(card.Generation).To(Equal(generation))
		})

		It("rejects an explicit host on the spec under strict field validation", func() {
			raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(card)
			Expect(err).NotTo(HaveOccurred())
			interfaces, found, err := unstructured.NestedSlice(raw, "spec", "supportedInterfaces")
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeTrue())
			interfaces[0].(map[string]any)["url"] = "http://other.invalid/"
			Expect(unstructured.SetNestedSlice(raw, interfaces, "spec", "supportedInterfaces")).To(Succeed())
			obj := &unstructured.Unstructured{Object: raw}
			err = k8sClient.Create(ctx, obj, client.FieldValidation(metav1.FieldValidationStrict))
			Expect(errors.IsBadRequest(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("supportedInterfaces[0].url"))
		})

		It("defaults the path and preserves preference order", func() {
			card.Spec.Capabilities = &api.AgentCapabilities{Streaming: true, PushNotifications: true}
			card.Spec.SupportedInterfaces = []api.AgentInterfaceSpec{
				{ProtocolBinding: a2a.TransportProtocolHTTPJSON, ProtocolVersion: a2a.Version, Path: "/a2a/v1"},
				{ProtocolBinding: a2a.TransportProtocolGRPC, ProtocolVersion: a2a.Version},
				card.Spec.SupportedInterfaces[0],
			}
			want := card.DeepCopy().Spec
			want.SupportedInterfaces[1].Path = "/"
			Expect(k8sClient.Create(ctx, card)).To(Succeed())
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, card)).To(Succeed()) })
			Expect(card.Spec).To(Equal(want))
		})

		It("requires interface metadata and a supported A2A binding and protocol version", func() {
			for _, change := range []func(*api.AgentCardSpec){
				func(s *api.AgentCardSpec) { s.Version = "" },
				func(s *api.AgentCardSpec) { s.DefaultInputModes = nil },
				func(s *api.AgentCardSpec) { s.DefaultOutputModes = nil },
				func(s *api.AgentCardSpec) { s.DefaultInputModes = []string{""} },
				func(s *api.AgentCardSpec) { s.SupportedInterfaces[0].ProtocolBinding = "invalid" },
				func(s *api.AgentCardSpec) { s.SupportedInterfaces[0].ProtocolVersion = "0.3" },
			} {
				invalid := card.DeepCopy()
				change(&invalid.Spec)
				Expect(errors.IsInvalid(k8sClient.Create(ctx, invalid))).To(BeTrue(), "%+v", invalid.Spec)
			}
		})

		It("only accepts invocation paths on the referenced Service", func() {
			for _, path := range []string{"https://other.invalid", "//other.invalid", "relative", "/../x", "/x?y", "/x#z"} {
				card.Spec.SupportedInterfaces[0].Path = path
				Expect(errors.IsInvalid(k8sClient.Create(ctx, card))).To(BeTrue(), path)
			}
		})
	})

	It("rejects a second name for the same Agent", func() {
		card.Name = "another-name"
		Expect(errors.IsInvalid(k8sClient.Create(ctx, card))).To(BeTrue())
	})

	It("rejects references that cannot name a local Agent", func() {
		for _, name := range []string{"", "other/agent", "bad.name", "1agent", strings.Repeat("a", 64)} {
			card.Spec.AgentRef.Name = name
			Expect(errors.IsInvalid(k8sClient.Create(ctx, card))).To(BeTrue(), name)
		}
	})

	It("requires a description and at least one named skill with a unique ID", func() {
		for _, change := range []func(*api.AgentCardSpec){
			func(s *api.AgentCardSpec) { s.Description = "" },
			func(s *api.AgentCardSpec) { s.Skills = []api.AgentSkill{} },
			func(s *api.AgentCardSpec) { s.Skills[0].ID = "" },
			func(s *api.AgentCardSpec) { s.Skills[0].Name = "" },
			func(s *api.AgentCardSpec) { s.Skills[1].ID = s.Skills[0].ID },
		} {
			invalid := card.DeepCopy()
			change(&invalid.Spec)
			Expect(errors.IsInvalid(k8sClient.Create(ctx, invalid))).To(BeTrue(), "%+v", invalid.Spec)
		}
	})
})
