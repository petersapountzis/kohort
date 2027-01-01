package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

func TestGatewayKubernetes(t *testing.T) {
	g := NewWithT(t)
	env := &envtest.Environment{
		UseExistingCluster:    new(false),
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	g.Expect(err).NotTo(HaveOccurred())
	t.Cleanup(func() { g.Expect(env.Stop()).To(Succeed()) })

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	kube, err := client.New(cfg, client.Options{})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(kube.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: demoNamespace}})).To(Succeed())
	gw, cache, err := New(ctx, cfg, demoNamespace)
	g.Expect(err).NotTo(HaveOccurred())

	// A card outside the configured namespace must never enter the initial list.
	_, outside := example("outside")
	outside.ObjectMeta = metav1.ObjectMeta{Name: outside.Name, Namespace: metav1.NamespaceDefault}
	g.Expect(gw.live.Create(ctx, outside)).To(Succeed())
	stopped := make(chan error, 1)
	go func() { stopped <- cache.Start(ctx) }()
	t.Cleanup(func() { g.Expect(<-stopped).To(Succeed()) })
	g.Expect(cache.WaitForCacheSync(ctx)).To(BeTrue())
	cached := func() ([]api.AgentCard, error) {
		var cards api.AgentCardList
		err := gw.cards.List(ctx, &cards)
		return cards.Items, err
	}
	g.Expect(cached()).To(BeEmpty())

	account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "caller", Namespace: demoNamespace}}
	g.Expect(kube.Create(ctx, account)).To(Succeed())
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: account.Name, Namespace: demoNamespace},
		Spec:       corev1.PodSpec{ServiceAccountName: account.Name, Containers: []corev1.Container{{Name: "caller", Image: privateImage}}},
	}
	g.Expect(kube.Create(ctx, pod)).To(Succeed())
	token := func(audience string) string {
		req := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{
			Audiences:      []string{audience},
			BoundObjectRef: &authenticationv1.BoundObjectReference{Kind: "Pod", APIVersion: "v1", Name: pod.Name, UID: pod.UID},
		}}
		g.Expect(kube.SubResource("token").Create(ctx, account, req)).To(Succeed())
		return req.Status.Token
	}
	_, err = gw.auth.Authenticate(ctx, token("other-gateway"))
	g.Expect(err).To(MatchError(ErrUnauthenticated))
	bearer := token(GatewayAudience)
	user, err := gw.auth.Authenticate(ctx, bearer)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(user.UID).To(Equal(string(account.UID)))
	g.Expect(user.Extra["authentication.kubernetes.io/pod-uid"]).To(ContainElement(string(pod.UID)))

	// Replace synthetic fixture identities and publish status through the API.
	agent, card := example(demoAgent)
	agent.UID, agent.Generation, card.Generation = "", 0, 0
	available := func(generation int64) metav1.Condition {
		return metav1.Condition{Type: api.ConditionAvailable, Status: metav1.ConditionTrue,
			ObservedGeneration: generation, LastTransitionTime: metav1.Now(), Reason: "Registered"}
	}
	g.Expect(gw.live.Create(ctx, agent)).To(Succeed())
	ready := available(agent.Generation)
	ready.Type = api.ConditionReady
	agent.Status.Conditions = []metav1.Condition{available(agent.Generation), ready}
	g.Expect(gw.live.Status().Update(ctx, agent)).To(Succeed())
	card.OwnerReferences[0].UID = agent.UID
	g.Expect(gw.live.Create(ctx, card)).To(Succeed())
	card.Status = api.AgentCardStatus{ExecutionMode: agent.Spec.Execution.Mode, Conditions: []metav1.Condition{available(card.Generation)}}
	g.Expect(gw.live.Status().Update(ctx, card)).To(Succeed())
	g.Eventually(cached, 5*time.Second).Should(HaveLen(1))

	describe := func() error {
		_, err := gw.describe(ctx, user, demoAgent)
		return err
	}
	g.Expect(describe()).To(MatchError(errForbidden))
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: "invoke-reviewer", Namespace: demoNamespace},
		Rules: []rbacv1.PolicyRule{{APIGroups: []string{api.SchemeGroupVersion.Group}, Resources: []string{"agents"},
			ResourceNames: []string{demoAgent}, Verbs: []string{"invoke"}}},
	}
	g.Expect(kube.Create(ctx, role)).To(Succeed())
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: role.Name, Namespace: demoNamespace},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: role.Name},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: account.Name, Namespace: demoNamespace}},
	}
	g.Expect(kube.Create(ctx, binding)).To(Succeed())
	search := func() ([]summary, error) {
		got, err := gw.search(ctx, user, query{Skill: demoSkill})
		return got.Agents, err
	}
	g.Eventually(search, 5*time.Second).Should(Equal([]summary{{Name: demoAgent,
		ExecutionMode: api.ExecutionOnDemand, Available: true, Skills: card.Spec.Skills[:1]}}))
	detail, err := gw.describe(ctx, user, demoAgent)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(detail.Parameters).To(Equal(agent.Spec.Parameters))
	_, err = gw.describe(ctx, user, "another-agent")
	g.Expect(err).To(MatchError(errForbidden))

	handler := gw.Handler()
	submit := func() (int, receipt) {
		w := request(handler, http.MethodPost, invokePath, demoPayload, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+bearer) })
		var result receipt
		g.Expect(json.Unmarshal(w.Body.Bytes(), &result)).To(Succeed())
		return w.Code, result
	}
	code, result := submit()
	g.Expect(code).To(Equal(http.StatusAccepted))
	g.Expect(result.UID).NotTo(BeEmpty())
	var run api.AgentRun
	g.Expect(gw.live.Get(ctx, client.ObjectKey{Name: result.Name, Namespace: demoNamespace}, &run)).To(Succeed())
	g.Expect(run.UID).To(Equal(result.UID))
	g.Expect(run.Spec.AgentRef.Name).To(Equal(demoAgent))
	g.Expect(run.Spec.ExpectedAgent).To(Equal(&api.AgentRevision{UID: agent.UID, Generation: agent.Generation}))
	g.Expect(kube.Delete(ctx, binding)).To(Succeed())
	g.Eventually(describe, 5*time.Second).Should(MatchError(errForbidden))
	g.Expect(search()).To(BeEmpty())
	code, _ = submit()
	g.Expect(code).To(Equal(http.StatusForbidden))
	var runs api.AgentRunList
	g.Expect(gw.live.List(ctx, &runs)).To(Succeed())
	g.Expect(runs.Items).To(HaveLen(1))
	g.Expect(gw.live.Delete(ctx, card)).To(Succeed())
	g.Eventually(cached, 5*time.Second).Should(BeEmpty())
}
