package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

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

func TestRestoreAgentContainerAndPort(t *testing.T) {
	agent := &agentsv1alpha1.Agent{}
	agent.Spec.Runtime.Image = "echo:v1"
	d := deploymentForAgent(agent)
	pod := &d.Spec.Template.Spec
	pod.Containers[0].Name = "sidecar"
	if !syncDeploymentSpec(&d.Spec, &agent.Spec) || len(pod.Containers) != 2 ||
		pod.Containers[0].Name != "sidecar" || pod.Containers[1].Name != "agent" {
		t.Fatal("expected the missing agent to be added alongside the sidecar")
	}

	container := &pod.Containers[1]
	container.Ports = nil
	if !syncDeploymentSpec(&d.Spec, &agent.Spec) || len(container.Ports) != 1 ||
		container.Ports[0].Name != "http" || container.Ports[0].ContainerPort != 8080 {
		t.Fatal("expected the missing HTTP port to be restored")
	}
	if syncDeploymentSpec(&d.Spec, &agent.Spec) {
		t.Fatal("a second pass should leave the restored Deployment unchanged")
	}
}

func TestRepairRuntimeDefaults(t *testing.T) {
	a := &agentsv1alpha1.Agent{}
	d := deploymentForAgent(a)
	pod := &d.Spec.Template.Spec
	c := &pod.Containers[0]
	pod.AutomountServiceAccountToken = nil
	c.ReadinessProbe = nil
	c.Ports[0].Protocol = corev1.ProtocolUDP
	if !syncDeploymentSpec(&d.Spec, &a.Spec) {
		t.Fatal("expected to repair drift")
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatal("agent workload should not mount API credentials")
	}
	if c.ReadinessProbe == nil || c.ReadinessProbe.TCPSocket == nil ||
		c.ReadinessProbe.TCPSocket.Port.StrVal != httpPortName || c.Ports[0].Protocol != corev1.ProtocolTCP {
		t.Fatal("expected a TCP readiness probe on the managed port")
	}
	c.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/health"}}}
	if syncDeploymentSpec(&d.Spec, &a.Spec) {
		t.Fatal("an existing application probe should be preserved")
	}
}

func TestResourceDrift(t *testing.T) {
	a := &agentsv1alpha1.Agent{}
	a.Spec.Runtime.Resources = &agentsv1alpha1.AgentResources{
		Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
	}
	d := deploymentForAgent(a)
	got := &d.Spec.Template.Spec.Containers[0].Resources
	got.Claims = []corev1.ResourceClaim{{Name: "gpu"}}
	got.Limits[corev1.ResourceCPU] = resource.MustParse("1000m")
	if syncDeploymentSpec(&d.Spec, &a.Spec) {
		t.Fatal("equivalent quantities should not trigger an update")
	}
	got.Limits[corev1.ResourceCPU] = resource.MustParse("2")
	if !syncDeploymentSpec(&d.Spec, &a.Spec) || got.Limits.Cpu().MilliValue() != 1000 {
		t.Fatal("expected the original CPU limit to be restored")
	}
	if len(got.Claims) != 1 || got.Claims[0].Name != "gpu" {
		t.Fatal("unexpected change to unmanaged claims")
	}
}

func TestAgentContainerEnvironment(t *testing.T) {
	const level, secretName = "debug", "credentials"
	runtime := agentsv1alpha1.AgentRuntime{
		Env: []corev1.EnvVar{{Name: "LOG_LEVEL", Value: level}},
		EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
		}}},
	}
	c := agentContainer(runtime)
	if len(c.Env) != 1 || c.Env[0].Name != "LOG_LEVEL" || c.Env[0].Value != level ||
		len(c.EnvFrom) != 1 || c.EnvFrom[0].SecretRef == nil || c.EnvFrom[0].SecretRef.Name != secretName {
		t.Fatal("expected the configured variable and Secret reference")
	}
	c.Env[0].Value = "info"
	c.EnvFrom[0].SecretRef.Name = "other"
	if runtime.Env[0].Value != level || runtime.EnvFrom[0].SecretRef.Name != secretName {
		t.Fatal("container environment must not share mutable data with the Agent")
	}
}
