package controller

import (
	"encoding/json"
	"testing"

	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

func TestCiliumDomainRules(t *testing.T) {
	g := NewWithT(t)
	agent := &api.Agent{ObjectMeta: metav1.ObjectMeta{Name: "researcher", Namespace: "lab"}}
	g.Expect(serviceTarget(agent).ciliumPolicy()).To(BeNil())
	egress := &api.EgressSpec{Mode: api.EgressDenyAll}
	agent.Spec.Security = &api.SecuritySpec{Egress: egress}
	g.Expect(serviceTarget(agent).ciliumPolicy()).To(BeNil())
	egress.Mode = api.EgressAllowList
	egress.Allow = []api.EgressRule{{CIDR: "2001:db8:1::/48", Port: 443}}
	g.Expect(serviceTarget(agent).ciliumPolicy()).To(BeNil())
	egress.Allow = append(egress.Allow,
		api.EgressRule{Domain: "api.example.org", Port: 443},
		api.EgressRule{Domain: "other.example.org", Port: 8443, TLS: new(false)},
		api.EgressRule{Domain: "api.example.org", Port: 9443, TLS: new(true)},
	)
	policy := serviceTarget(agent).ciliumPolicy()
	g.Expect(policy).NotTo(BeNil())
	data, err := json.Marshal(policy.DeepCopy())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(data).To(MatchJSON(`{
	  "status":{},"apiVersion":"cilium.io/v2","kind":"CiliumNetworkPolicy",
	  "metadata":{"name":"researcher","namespace":"lab"},
	  "spec":{
	    "endpointSelector":{"matchLabels":{"k8s:agents.kohort.dev/name":"researcher"}},
	    "egress":[
	      {"toFQDNs":[{"matchName":"api.example.org"}],"toPorts":[{"ports":[{"protocol":"TCP","port":"443"}],"serverNames":["api.example.org"]}]},
	      {"toFQDNs":[{"matchName":"other.example.org"}],"toPorts":[{"ports":[{"protocol":"TCP","port":"8443"}]}]},
	      {"toFQDNs":[{"matchName":"api.example.org"}],"toPorts":[{"ports":[{"protocol":"TCP","port":"9443"}],"serverNames":["api.example.org"]}]},
	      {"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],
	       "toPorts":[{"ports":[{"protocol":"UDP","port":"53"},{"protocol":"TCP","port":"53"}],
	         "rules":{"dns":[{"matchName":"api.example.org"},{"matchName":"other.example.org"}]}}]}
	    ]
	  }
	}`))
}
