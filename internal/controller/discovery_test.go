package controller

import (
	"fmt"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

func TestDecodeAgentCard(t *testing.T) {
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "counter", Namespace: "lab"}}
	const base = "http://counter.lab.svc.cluster.local"
	const runtimeCard = `{
		"name":"Counter", "description":"Analyze text.", "version":"2",
		"defaultInputModes":["text/plain"], "defaultOutputModes":["application/json"],
		"capabilities":{"streaming":true},
		"skills":[{"id":"count","name":"Count","description":"Count words","tags":["words"]},{"id":"stats","name":"Statistics"}],
		"supportedInterfaces":[%s]
	}`
	endpoint := func(url string) string {
		return fmt.Sprintf(`{"url":%q,"protocolVersion":"1.0","protocolBinding":"JSONRPC"}`, url)
	}

	t.Run("preserves skills and only managed interfaces", func(t *testing.T) {
		g := NewWithT(t)
		interfaces := strings.Join([]string{endpoint("http://external.invalid"), endpoint(base + "/rpc"), endpoint(base)}, ",")
		card, err := decodeAgentCard([]byte(fmt.Sprintf(runtimeCard, interfaces)), service)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(card).To(Equal(&api.CardDefinition{
			Description: "Analyze text.", Version: "2", DefaultInputModes: []string{"text/plain"}, DefaultOutputModes: []string{"application/json"},
			Capabilities: &api.AgentCapabilities{Streaming: true},
			Skills:       []api.AgentSkill{{ID: "count", Name: "Count", Description: "Count words", Tags: []string{"words"}}, {ID: "stats", Name: "Statistics"}},
			SupportedInterfaces: []api.AgentInterfaceSpec{
				{ProtocolBinding: a2a.TransportProtocolJSONRPC, ProtocolVersion: a2a.Version, Path: "/rpc"},
				{ProtocolBinding: a2a.TransportProtocolJSONRPC, ProtocolVersion: a2a.Version, Path: "/"},
			},
		}))
	})

	valid := fmt.Sprintf(runtimeCard, endpoint(base))
	for name, data := range map[string]string{
		"malformed JSON":         "{",
		"missing skill ID":       strings.Replace(valid, `"id":"count",`, "", 1),
		"missing skill name":     strings.Replace(valid, `"name":"Statistics"`, `"name":""`, 1),
		"wrong protocol version": strings.Replace(valid, "1.0", "0.3", 1),
		"unsupported transport":  strings.Replace(valid, "JSONRPC", "OTHER", 1),
		"foreign namespace":      strings.Replace(valid, base, "http://counter.other.svc.cluster.local", 1),
		"host suffix":            strings.Replace(valid, base, base+".external.invalid", 1),
		"alternate port":         strings.Replace(valid, base, base+":8080", 1),
		"userinfo":               strings.Replace(valid, "http://", "http://user@", 1),
		"query":                  strings.Replace(valid, base, base+"/rpc?q=1", 1),
		"fragment":               strings.Replace(valid, base, base+"#fragment", 1),
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			_, err := decodeAgentCard([]byte(data), service)
			g.Expect(err).To(HaveOccurred())
		})
	}
}
