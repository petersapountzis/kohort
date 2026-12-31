package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/types"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

const (
	agentsPath   = "/v1/agents"
	agentPath    = agentsPath + "/" + demoAgent
	invokePath   = agentPath + "/invoke"
	demoPayload  = `{"parameters":{"pullRequest":"kohort#42"}}`
	bearerHeader = "Bearer valid"
)

func request(handler http.Handler, method, path, payload string, customize ...func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(payload))
	req.Header.Set("Authorization", bearerHeader)
	req.Header.Set("Content-Type", "application/json")
	for _, f := range customize {
		f(req)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func TestHTTPDiscoveryAndSubmission(t *testing.T) {
	g := NewWithT(t)
	agent, card := example(demoAgent)
	allowed := permissions{demoAgent: true}
	gw := fixture(t, allowed, agent, card)
	handler := gw.Handler()
	for _, path := range []string{agentsPath + "?skill=check-pr-size&tag=review", agentPath} {
		w := request(handler, http.MethodGet, path, "")
		g.Expect(w.Code).To(Equal(http.StatusOK))
		g.Expect(w.Header().Get("Cache-Control")).To(Equal("no-store"))
		g.Expect(w.Body.String()).To(ContainSubstring(demoAgent))
		g.Expect(w.Body.String()).NotTo(ContainSubstring(privateImage))
	}
	denied := func(r *http.Request) { r.Header.Set("X-Remote-User", "admin") }
	delete(allowed, demoAgent)
	g.Expect(request(handler, http.MethodPost, invokePath, demoPayload, denied).Code).To(Equal(http.StatusForbidden))
	g.Expect(request(handler, http.MethodGet, agentPath, "").Code).To(Equal(http.StatusForbidden))
	allowed[demoAgent] = true
	w := request(handler, http.MethodPost, invokePath, demoPayload)
	g.Expect(w.Code).To(Equal(http.StatusAccepted))
	var got receipt
	g.Expect(json.Unmarshal(w.Body.Bytes(), &got)).To(Succeed())
	var runs api.AgentRunList
	g.Expect(gw.live.List(t.Context(), &runs)).To(Succeed())
	g.Expect(runs.Items).To(HaveLen(1))
	run := runs.Items[0]
	g.Expect(run.Namespace).To(Equal(demoNamespace))
	g.Expect(run.Name).To(Equal(got.Name))
	g.Expect(run.Spec.AgentRef.Name).To(Equal(demoAgent))
	g.Expect(string(run.Spec.Parameters[demoInput].Raw)).To(Equal(`"kohort#42"`))
}

func TestRejectedHTTPRequestsNeverRun(t *testing.T) {
	a, c := example(demoAgent)
	gw := fixture(t, permissions{demoAgent: true}, a, c)
	handler := gw.Handler()
	for _, tc := range []struct {
		body string
		code int
		edit func(*http.Request)
	}{
		{demoPayload, 401, func(r *http.Request) { r.Header.Del("Authorization") }},
		{demoPayload, 401, func(r *http.Request) { r.Header.Add("Authorization", bearerHeader) }},
		{demoPayload, 403, func(r *http.Request) { r.Header.Set("Origin", "null") }},
		{demoPayload, 415, func(r *http.Request) { r.Header.Del("Content-Type") }},
		{strings.Repeat("a", maxRequestBytes+1), 413, nil},
		{`{"agentRef":{"name":"somewhere"}}`, 400, nil},
		{`{"parameters":{},"parameters":{}}`, 400, nil},
		{`null  `, 400, nil},
		{`{"parameters":null}`, 422, nil},
		{`{"parameters":{"pullRequest":"a","pullRequest":"b"}}`, 422, nil},
		{`{"parameters":{"pullRequest":42}}`, 422, nil},
		{`{"parameters":{"pullRequest":"a","image":"other"}}`, 422, nil},
		{`{}`, 422, nil},
	} {
		w := request(handler, http.MethodPost, invokePath, tc.body, func(r *http.Request) {
			if tc.edit != nil {
				tc.edit(r)
			}
		})
		if w.Code != tc.code {
			t.Errorf("got %d, want %d for %.52s", w.Code, tc.code, tc.body)
		}
	}
	g := NewWithT(t)
	var runs api.AgentRunList
	g.Expect(gw.live.List(t.Context(), &runs)).To(Succeed())
	g.Expect(runs.Items).To(BeEmpty())
}

func TestInvocationReadsLiveAgentAndPreservesIntegers(t *testing.T) {
	g := NewWithT(t)
	a, _ := example(demoAgent)
	a.Spec.Discovery = nil
	a.Spec.Parameters[0].Type = "integer"
	gw := fixture(t, permissions{demoAgent: true}, a)
	handler := gw.Handler()
	g.Expect(request(handler, http.MethodGet, agentPath, "").Code).To(Equal(404))
	body := `{"parameters":{"pullRequest":9223372036854775807}}`
	g.Expect(request(handler, http.MethodPost, invokePath, body).Code).To(Equal(202))
	var runs api.AgentRunList
	g.Expect(gw.live.List(t.Context(), &runs)).To(Succeed())
	g.Expect(string(runs.Items[0].Spec.Parameters[demoInput].Raw)).To(Equal("9223372036854775807"))
	var agent api.Agent
	g.Expect(gw.live.Get(t.Context(), types.NamespacedName{Name: demoAgent, Namespace: demoNamespace}, &agent)).To(Succeed())
	agent.Generation++
	g.Expect(gw.live.Update(t.Context(), &agent)).To(Succeed())
	g.Expect(request(handler, http.MethodPost, invokePath, body).Code).To(Equal(503))
	agent.Spec.Execution.Mode = api.ExecutionService
	g.Expect(gw.live.Update(t.Context(), &agent)).To(Succeed())
	g.Expect(request(handler, http.MethodPost, invokePath, body).Code).To(Equal(501))
}
