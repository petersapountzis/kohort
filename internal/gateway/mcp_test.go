package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/gomega"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

type bearerTransport struct{ http.RoundTripper }

func (bt bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", bearerHeader)
	return bt.RoundTripper.RoundTrip(r)
}

func TestMCPOverHTTPS(t *testing.T) {
	g := NewWithT(t)
	a, c := example(demoAgent)
	a.Spec.Parameters[0].Type = "integer"
	c.Spec.Parameters[0].Type = a.Spec.Parameters[0].Type
	// Both execution modes can advertise the same skill. A Service's internal
	// address must stay private even when its card is visible.
	service, runtimeCard := example("review-service")
	service.Spec.Execution.Mode = api.ExecutionService
	service.Spec.Discovery = &api.DiscoverySpec{Protocol: "A2A"}
	service.Spec.Parameters, service.Spec.Runtime.Args = nil, nil
	runtimeCard.Spec.Parameters = nil
	runtimeCard.Annotations["agents.kohort.dev/card-source"] = "A2A"
	runtimeCard.Status.ExecutionMode = api.ExecutionService
	const endpoint = "http://review-service.team-a.svc.cluster.local/"
	runtimeCard.Status.SupportedInterfaces = []a2a.AgentInterface{{URL: endpoint}}
	allowed := permissions{demoAgent: true, service.Name: true}
	gw := fixture(t, allowed, a, c, service, runtimeCard)
	handler := gw.Handler()
	g.Expect(request(handler, http.MethodPost, "/mcp", "", func(r *http.Request) { r.Header.Del("Authorization") }).Code).To(Equal(401))
	g.Expect(request(handler, http.MethodPost, "/mcp", "", func(r *http.Request) { r.Header.Set("Origin", "https://other.invalid") }).Code).To(Equal(403))
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	hc := server.Client()
	hc.Transport = bearerTransport{hc.Transport}
	client := mcp.NewClient(&mcp.Implementation{Name: "planner", Version: "1"}, nil)
	s, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: server.URL + "/mcp", HTTPClient: hc, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	g.Expect(err).NotTo(HaveOccurred())
	defer func() { _ = s.Close() }()
	tools, err := s.ListTools(ctx, nil)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(tools.Tools).To(ConsistOf(HaveField("Name", searchTool), HaveField("Name", describeTool), HaveField("Name", invokeTool)))
	call := func(name string, args string, wantError bool) string {
		t.Helper()
		result, callErr := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
		g.Expect(callErr).NotTo(HaveOccurred())
		g.Expect(result.IsError).To(Equal(wantError), "%v", result.Content)
		text := result.Content[0].(*mcp.TextContent).Text
		if !wantError {
			encoded, e := json.Marshal(result.StructuredContent)
			g.Expect(e).NotTo(HaveOccurred())
			g.Expect(encoded).To(MatchJSON(text))
		}
		return text
	}
	found := call(searchTool, `{"tag":"review"}`, false)
	g.Expect(found).NotTo(ContainSubstring(endpoint))
	var matches results
	g.Expect(json.Unmarshal([]byte(found), &matches)).To(Succeed())
	g.Expect(matches.Agents).To(Equal([]summary{
		{Name: demoAgent, ExecutionMode: api.ExecutionOnDemand, Available: true, Skills: c.Spec.Skills[:1]},
		{Name: service.Name, ExecutionMode: api.ExecutionService, Available: true, Skills: runtimeCard.Spec.Skills[:1]},
	}))
	const serviceLookup = `{"name":"review-service"}`
	g.Expect(call(describeTool, serviceLookup, false)).NotTo(ContainSubstring(endpoint))
	g.Expect(call(invokeTool, serviceLookup, true)).To(Equal(errUnsupported.Error()))
	delete(allowed, service.Name)
	call(describeTool, serviceLookup, true)
	g.Expect(call(searchTool, `{"skill":"other"}`, false)).To(MatchJSON(`{"agents":[]}`))
	const lookup = `{"name":"pr-size"}`
	g.Expect(call(describeTool, lookup, false)).To(ContainSubstring(demoInput))
	call(searchTool, `{"namespace":"other"}`, true)
	call(invokeTool, `{"name":"pr-size","parameters":{"pullRequest":1.0}}`, true)
	g.Expect(call(invokeTool, `{"name":"pr-size","parameters":{"pullRequest":"private-input"}}`, true)).NotTo(ContainSubstring("private-input"))
	const invoke = `{"name":"pr-size","parameters":{"pullRequest":9223372036854775807}}`
	g.Expect(call(invokeTool, invoke, false)).To(ContainSubstring("run-"))
	delete(allowed, demoAgent)
	call(invokeTool, invoke, true)
	call(describeTool, lookup, true)
	g.Expect(call(searchTool, `{}`, false)).To(MatchJSON(`{"agents":[]}`))
	var runs api.AgentRunList
	g.Expect(gw.live.List(ctx, &runs)).To(Succeed())
	g.Expect(runs.Items).To(HaveLen(1))
	g.Expect(string(runs.Items[0].Spec.Parameters[demoInput].Raw)).To(Equal("9223372036854775807"))
}
