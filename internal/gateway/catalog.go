package gateway

import (
	"cmp"
	"context"
	"errors"
	"slices"

	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

const (
	skillIndex = "skillID"
	tagIndex   = "skillTag"
)

// Public failures are deliberately independent of Kubernetes error strings.
var (
	errInvalid     = errors.New("invalid request")
	errForbidden   = errors.New("invoke permission denied")
	errMissing     = errors.New("agent not found")
	errUnavailable = errors.New("gateway dependency unavailable")
)

type access interface {
	Authenticate(context.Context, string) (authenticationv1.UserInfo, error)
	CanInvoke(context.Context, authenticationv1.UserInfo, string) (bool, error)
}

// Gateway shares lookup and authorization rules between REST and MCP.
// Only cards are cached. Reads of the Agent and all authorization decisions are live.
type Gateway struct {
	namespace string
	cards     client.Reader
	live      client.Client
	auth      access
}

// New configures a gateway and its namespace-scoped card watch. The caller
// must start and synchronize the returned cache before accepting traffic.
func New(ctx context.Context, cfg *rest.Config, namespace string) (*Gateway, cache.Cache, error) {
	if len(validation.ValidateNamespaceName(namespace, false)) != 0 {
		return nil, nil, errors.New("a valid namespace is required")
	}
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		return nil, nil, err
	}
	live, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, nil, err
	}
	reviews, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	cards, err := cache.New(cfg, cache.Options{
		Scheme: scheme, DefaultNamespaces: map[string]cache.Config{namespace: {}},
		ReaderFailOnMissingInformer: true,
	})
	if err != nil {
		return nil, nil, err
	}
	for name, index := range cardIndexes {
		if err := cards.IndexField(ctx, &api.AgentCard{}, name, index); err != nil {
			return nil, nil, err
		}
	}
	return &Gateway{namespace: namespace, live: live, cards: cards, auth: &Authorizer{Namespace: namespace, Reviews: reviews}}, cards, nil
}

var cardIndexes = map[string]client.IndexerFunc{
	skillIndex: func(o client.Object) []string {
		skills := o.(*api.AgentCard).Spec.Skills
		ids := make([]string, 0, len(skills))
		for _, skill := range skills {
			ids = append(ids, skill.ID)
		}
		return ids
	},
	tagIndex: func(o client.Object) []string {
		var tags []string
		for _, skill := range o.(*api.AgentCard).Spec.Skills {
			tags = append(tags, skill.Tags...)
		}
		return tags
	},
}

// Only explicit public fields cross the gateway. In particular no runtime,
// annotations, Service URLs or raw status messages are serialized.
type summary struct {
	Name          string            `json:"name"`
	ExecutionMode api.ExecutionMode `json:"executionMode"`
	Available     bool              `json:"available"`
	Skills        []api.AgentSkill  `json:"skills"`
}

type description struct {
	summary
	Description string          `json:"description"`
	Version     string          `json:"version,omitempty"`
	Parameters  []api.Parameter `json:"parameters,omitempty"`
}

type query struct {
	Skill string `json:"skill,omitempty"`
	Tag   string `json:"tag,omitempty"`
}

type results struct {
	Agents []summary `json:"agents"`
}

func (q query) match(skills []api.AgentSkill) []api.AgentSkill {
	out := make([]api.AgentSkill, 0, len(skills))
	for _, skill := range skills {
		if (q.Skill == "" || q.Skill == skill.ID) && (q.Tag == "" || slices.Contains(skill.Tags, q.Tag)) {
			out = append(out, skill)
		}
	}
	return out
}

func (g *Gateway) search(ctx context.Context, user authenticationv1.UserInfo, q query) (results, error) {
	opts := []client.ListOption{client.InNamespace(g.namespace)}
	// Intersect on a single skill below. Two independent indexes could match
	// the ID on one skill and the tag on another.
	if q.Skill != "" {
		opts = append(opts, client.MatchingFields{skillIndex: q.Skill})
	} else if q.Tag != "" {
		opts = append(opts, client.MatchingFields{tagIndex: q.Tag})
	}
	var list api.AgentCardList
	if err := g.cards.List(ctx, &list, opts...); err != nil {
		return results{}, errUnavailable
	}
	out := results{Agents: make([]summary, 0, len(list.Items))}
	for i := range list.Items {
		card := &list.Items[i]
		skills := q.match(card.Spec.Skills)
		if len(skills) == 0 {
			continue
		}
		agent, err := g.target(ctx, user, card.Name)
		if errors.Is(err, errForbidden) || errors.Is(err, errMissing) {
			continue
		}
		if err != nil {
			return results{}, err
		}
		if currentCard(agent, card) {
			out.Agents = append(out.Agents, cardSummary(agent, card, skills))
		}
	}
	slices.SortFunc(out.Agents, func(a, b summary) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (g *Gateway) describe(ctx context.Context, user authenticationv1.UserInfo, name string) (description, error) {
	agent, err := g.target(ctx, user, name)
	if err != nil {
		return description{}, err
	}
	var card api.AgentCard
	err = g.cards.Get(ctx, client.ObjectKeyFromObject(agent), &card)
	if apierrors.IsNotFound(err) {
		return description{}, errMissing
	}
	if err != nil {
		return description{}, errUnavailable
	}
	if !currentCard(agent, &card) {
		return description{}, errMissing
	}
	return description{
		summary:     cardSummary(agent, &card, card.Spec.Skills),
		Description: card.Spec.Description, Version: card.Spec.Version, Parameters: card.Spec.Parameters,
	}, nil
}

func (g *Gateway) target(ctx context.Context, user authenticationv1.UserInfo, name string) (*api.Agent, error) {
	if len(validation.NameIsDNS1035Label(name, false)) != 0 {
		return nil, errInvalid
	}
	allowed, err := g.auth.CanInvoke(ctx, user, name)
	if err != nil {
		return nil, errUnavailable
	}
	if !allowed {
		return nil, errForbidden
	}
	var agent api.Agent
	err = g.live.Get(ctx, client.ObjectKey{Name: name, Namespace: g.namespace}, &agent)
	if apierrors.IsNotFound(err) || !agent.DeletionTimestamp.IsZero() {
		return nil, errMissing
	}
	if err != nil {
		return nil, errUnavailable
	}
	return &agent, nil
}

func currentCard(agent *api.Agent, card *api.AgentCard) bool {
	d := agent.Spec.Discovery
	owner := metav1.GetControllerOf(card)
	if d == nil || owner == nil || owner.UID != agent.UID || owner.Name != agent.Name || owner.Kind != "Agent" ||
		owner.APIVersion != api.SchemeGroupVersion.String() || !card.DeletionTimestamp.IsZero() ||
		card.Spec.AgentRef.Name != agent.Name || card.Status.ExecutionMode != agent.Spec.Execution.Mode ||
		!equality.Semantic.DeepEqual(card.Spec.Parameters, agent.Spec.Parameters) {
		return false
	}
	if d.Static != nil {
		return equality.Semantic.DeepEqual(*d.Static, card.Spec.CardDefinition)
	}
	return d.Protocol == "A2A" && card.Annotations["agents.kohort.dev/card-source"] == "A2A"
}

func conditionTrue(conditions []metav1.Condition, name string, generation int64) bool {
	c := meta.FindStatusCondition(conditions, name)
	return c != nil && c.ObservedGeneration == generation && c.Status == metav1.ConditionTrue
}

func cardSummary(agent *api.Agent, card *api.AgentCard, skills []api.AgentSkill) summary {
	return summary{Name: agent.Name, ExecutionMode: agent.Spec.Execution.Mode, Skills: skills,
		Available: conditionTrue(card.Status.Conditions, api.ConditionAvailable, card.Generation) &&
			conditionTrue(agent.Status.Conditions, api.ConditionAvailable, agent.Generation)}
}
