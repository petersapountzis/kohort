package controller

import (
	"testing"

	agentsv1alpha1 "github.com/petersapountzis/kohort/api/v1alpha1"
)

func TestDeploymentForAgentPort(t *testing.T) {
	custom := int32(9090)
	for _, tc := range []struct {
		name string
		port *int32
		want int32
	}{
		{"omitted", nil, 8080},
		{"configured", &custom, 9090},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &agentsv1alpha1.Agent{}
			agent.Spec.Runtime.Port = tc.port
			deployment := deploymentForAgent(agent)
			port := deployment.Spec.Template.Spec.Containers[0].Ports[0]
			if port.Name != "http" || port.ContainerPort != tc.want {
				t.Fatalf("got port %+v, want http on %d", port, tc.want)
			}
		})
	}
}
