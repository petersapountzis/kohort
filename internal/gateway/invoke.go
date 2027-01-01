package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	authenticationv1 "k8s.io/api/authentication/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	kjson "sigs.k8s.io/json"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
	"github.com/petersapountzis/kohort/internal/parameters"
)

var (
	errUnsupported = errors.New("only OnDemand Agents can be invoked through this gateway")
	errNotReady    = errors.New("agent is not ready")
	errParameters  = errors.New("parameters do not match the Agent contract")
	errSubmission  = errors.New("could not confirm AgentRun creation")
)

// Keep raw JSON until the shared parameter renderer validates it. Decoding
// through float64 would round large integers and accept some decimal inputs.
type invocation struct {
	Parameters json.RawMessage `json:"parameters,omitempty"`
}

type receipt struct {
	Name string    `json:"name"`
	UID  types.UID `json:"uid"`
}

func decodeObject(data []byte, target any) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return errInvalid
	}
	strict, err := kjson.UnmarshalStrict(data, target)
	if err != nil || len(strict) > 0 {
		return errInvalid
	}
	return nil
}

func (in invocation) values() (map[string]apiextensionsv1.JSON, error) {
	if in.Parameters == nil {
		return nil, nil
	}
	var raw map[string]json.RawMessage
	if err := decodeObject(in.Parameters, &raw); err != nil || raw == nil || len(raw) > 64 {
		return nil, errParameters
	}
	out := make(map[string]apiextensionsv1.JSON, len(raw))
	for k, value := range raw {
		out[k] = apiextensionsv1.JSON{Raw: value}
	}
	return out, nil
}

// invoke requires a fresh permission check, even after a successful search.
// The controller independently validates the AgentRun before creating its workload.
func (g *Gateway) invoke(ctx context.Context, user authenticationv1.UserInfo, name string, in invocation) (receipt, error) {
	agent, err := g.target(ctx, user, name)
	if err != nil {
		return receipt{}, err
	}
	if agent.Spec.Execution.Mode != api.ExecutionOnDemand {
		return receipt{}, errUnsupported
	}
	if !conditionTrue(agent.Status.Conditions, api.ConditionReady, agent.Generation) {
		return receipt{}, errNotReady
	}
	values, err := in.values()
	if err != nil {
		return receipt{}, err
	}
	if err := parameters.Validate(&agent.Spec); err != nil {
		return receipt{}, errNotReady
	}
	if _, err := parameters.Render(&agent.Spec, values); err != nil {
		return receipt{}, errParameters
	}
	run := &api.AgentRun{
		ObjectMeta: metav1.ObjectMeta{Namespace: g.namespace, GenerateName: "run-"},
		Spec: api.AgentRunSpec{
			AgentRef: api.AgentReference{Name: agent.Name}, Parameters: values,
			ExpectedAgent: &api.AgentRevision{UID: agent.UID, Generation: agent.Generation},
		},
	}
	// Reject API servers that would silently drop the revision guard.
	if err := g.live.Create(ctx, run, client.FieldValidation(metav1.FieldValidationStrict)); err != nil {
		return receipt{}, errSubmission
	}
	return receipt{Name: run.Name, UID: run.UID}, nil
}
