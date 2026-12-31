package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

const (
	demoNamespace = "team-a"
	demoAgent     = "pr-size"
	demoSkill     = "check-pr-size"
	demoTag       = "review"
	demoInput     = "pullRequest"
	privateImage  = "private.invalid/reviewer:v1"
)

type permissions map[string]bool

func (p permissions) Authenticate(_ context.Context, token string) (authenticationv1.UserInfo, error) {
	if token != "valid" {
		return authenticationv1.UserInfo{}, ErrUnauthenticated
	}
	return acceptedToken().User, nil
}

func (p permissions) CanInvoke(_ context.Context, _ authenticationv1.UserInfo, name string) (bool, error) {
	if p == nil {
		return false, errors.New("internal access failure")
	}
	return p[name], nil
}

func example(name string) (*api.Agent, *api.AgentCard) {
	agent := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: demoNamespace, UID: types.UID("uid-" + name), Generation: 2},
		Spec: api.AgentSpec{
			Execution:  api.ExecutionSpec{Mode: api.ExecutionOnDemand},
			Runtime:    api.AgentRuntime{Image: privateImage, Args: []string{"${pullRequest}"}},
			Parameters: []api.Parameter{{Name: demoInput, Type: "string", Required: true}},
			Discovery: &api.DiscoverySpec{Static: &api.CardDefinition{
				Description: "Check a PR", Skills: []api.AgentSkill{
					{ID: demoSkill, Name: "Review", Tags: []string{demoTag}},
					{ID: "docs", Name: "Proofread", Tags: []string{"text"}},
				},
			}},
		},
	}
	available := metav1.Condition{Type: api.ConditionAvailable, Status: metav1.ConditionTrue, ObservedGeneration: agent.Generation}
	agent.Status.Conditions = []metav1.Condition{available, {Type: api.ConditionReady, Status: metav1.ConditionTrue, ObservedGeneration: agent.Generation}}
	card := &api.AgentCard{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: demoNamespace, Generation: 2,
			Annotations:     map[string]string{"internal": "hidden-annotation"},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))}},
		Spec:   api.AgentCardSpec{AgentRef: api.AgentReference{Name: name}, Parameters: agent.Spec.Parameters, CardDefinition: *agent.Spec.Discovery.Static},
		Status: api.AgentCardStatus{ExecutionMode: api.ExecutionOnDemand, Conditions: []metav1.Condition{available}},
	}
	return agent, card.DeepCopy()
}

func fixture(t *testing.T, auth permissions, objects ...client.Object) *Gateway {
	t.Helper()
	scheme := runtime.NewScheme()
	NewWithT(t).Expect(api.AddToScheme(scheme)).To(Succeed())
	builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...)
	for name, index := range cardIndexes {
		builder.WithIndex(&api.AgentCard{}, name, index)
	}
	c := builder.Build()
	return &Gateway{namespace: demoNamespace, live: c, cards: c, auth: auth}
}

func TestSearch(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	user := acceptedToken().User
	a, c := example(demoAgent)
	b, d := example("alpha")
	d.Status.Conditions[0].ObservedGeneration--
	outside, other := example("foreign")
	outside.Namespace, other.Namespace = "other", "other"
	denied, secret := example("deployer")
	auth := permissions{a.Name: true, b.Name: true, outside.Name: true}
	gw := fixture(t, auth, a, b, c, d, outside, other, denied, secret)
	for _, q := range []query{{Skill: demoSkill}, {Tag: demoTag}, {Skill: demoSkill, Tag: demoTag}} {
		list, err := gw.search(ctx, user, q)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(list.Agents).To(Equal([]summary{
			{Name: b.Name, ExecutionMode: api.ExecutionOnDemand, Skills: d.Spec.Skills[:1]},
			{Name: a.Name, ExecutionMode: api.ExecutionOnDemand, Available: true, Skills: c.Spec.Skills[:1]},
		}))
	}
	list, err := gw.search(ctx, user, query{Skill: demoSkill, Tag: "text"})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(list.Agents).To(BeEmpty())
	detail, err := gw.describe(ctx, user, demoAgent)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(detail.Parameters).To(Equal(c.Spec.Parameters))
	data, err := json.Marshal(detail)
	g.Expect(err).NotTo(HaveOccurred())
	for _, private := range []string{privateImage, "hidden-annotation", "ownerReferences", "uid-pr-size"} {
		g.Expect(strings.Contains(string(data), private)).To(BeFalse())
	}
	delete(auth, a.Name)
	_, err = gw.describe(ctx, user, demoAgent)
	g.Expect(err).To(MatchError(errForbidden))
	gw.auth = permissions(nil)
	_, err = gw.search(ctx, user, query{})
	g.Expect(err).To(MatchError(errUnavailable))
}

func TestCatalogIgnoresStaleOrForeignCards(t *testing.T) {
	for name, change := range map[string]func(*api.Agent, *api.AgentCard){
		"opt out":        func(a *api.Agent, _ *api.AgentCard) { a.Spec.Discovery = nil },
		"unmanaged":      func(_ *api.Agent, c *api.AgentCard) { c.OwnerReferences = nil },
		"recreated":      func(a *api.Agent, _ *api.AgentCard) { a.UID = "new" },
		"stale contract": func(_ *api.Agent, c *api.AgentCard) { c.Spec.Parameters[0].Name = "old" },
		"drifted skill":  func(_ *api.Agent, c *api.AgentCard) { c.Spec.Skills[0].ID = "old" },
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			a, c := example(demoAgent)
			change(a, c)
			gw := fixture(t, permissions{a.Name: true}, a, c)
			found, err := gw.search(t.Context(), acceptedToken().User, query{})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(found.Agents).To(BeEmpty())
			_, err = gw.describe(t.Context(), acceptedToken().User, demoAgent)
			g.Expect(err).To(MatchError(errMissing))
		})
	}
}
