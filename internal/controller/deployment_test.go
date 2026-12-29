package controller

import (
	"encoding/json"
	"maps"
	"reflect"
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
			if *port.Name != httpPortName || *port.ContainerPort != tc.want {
				t.Fatalf("got port %+v, want http on %d", port, tc.want)
			}
		})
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
	if len(c.Env) != 1 || *c.Env[0].Name != "LOG_LEVEL" || *c.Env[0].Value != level ||
		len(c.EnvFrom) != 1 || c.EnvFrom[0].SecretRef == nil || *c.EnvFrom[0].SecretRef.Name != secretName {
		t.Fatal("expected the configured variable and Secret reference")
	}
	*c.Env[0].Value = "info"
	*c.EnvFrom[0].SecretRef.Name = "other"
	if runtime.Env[0].Value != level || runtime.EnvFrom[0].SecretRef.Name != secretName {
		t.Fatal("container environment must not share mutable data with the Agent")
	}
}

func TestDeploymentApplyConfiguration(t *testing.T) {
	a := &agentsv1alpha1.Agent{}
	a.Name = "echo"
	a.Namespace = "default"
	a.Spec.Runtime.Image = "example.invalid/agent:v1"
	d := deploymentForAgent(a)
	if *d.Name != a.Name || *d.Namespace != a.Namespace || *d.Spec.Replicas != 1 {
		t.Fatal("expected Agent identity and one default replica")
	}
	labels := agentSelector(a)
	if !maps.Equal(labels, d.Labels) || !maps.Equal(labels, d.Spec.Selector.MatchLabels) || !maps.Equal(labels, d.Spec.Template.Labels) {
		t.Fatal("Deployment, selector and Pod labels must agree")
	}
	pod := d.Spec.Template.Spec
	if *pod.AutomountServiceAccountToken || len(pod.Containers) != 1 || *pod.Containers[0].Image != a.Spec.Runtime.Image {
		t.Fatal("expected the supplied container with token automount disabled")
	}
	a.Spec.Replicas = new(int32(0))
	if *deploymentForAgent(a).Spec.Replicas != 0 {
		t.Fatal("explicit scale to zero must be preserved")
	}
}

func TestContainerApplyFields(t *testing.T) {
	ref := corev1.LocalObjectReference{Name: "container-config"}
	config := agentsv1alpha1.AgentRuntime{
		Image: "workload:v1", Port: new(int32(9000)),
		Resources: &agentsv1alpha1.AgentResources{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
		},
		Env: []corev1.EnvVar{
			{Name: "EMPTY", Value: ""},
			{Name: "POD", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.name"}}},
			{Name: "CPU", ValueFrom: &corev1.EnvVarSource{ResourceFieldRef: &corev1.ResourceFieldSelector{
				ContainerName: "agent", Resource: "requests.cpu", Divisor: resource.MustParse("1m")}}},
			{Name: "MODE", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
				LocalObjectReference: ref, Key: "mode", Optional: new(false)}}},
			{Name: "TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: ref, Key: "token"}}},
			{Name: "FILE", ValueFrom: &corev1.EnvVarSource{FileKeyRef: &corev1.FileKeySelector{
				VolumeName: "files", Path: "config.env", Key: "key", Optional: new(true)}}},
		},
		EnvFrom: []corev1.EnvFromSource{
			{Prefix: "CFG_", ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: ref, Optional: new(true)}},
			{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: ref, Optional: new(false)}},
		},
	}
	c := agentContainer(config)
	if c.Env[0].Value == nil || c.Env[1].Value != nil || c.Env[4].ValueFrom.SecretKeyRef.Optional != nil {
		t.Fatal("lost distinction between omitted and explicit values")
	}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var got corev1.Container
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Env, config.Env) || !reflect.DeepEqual(got.EnvFrom, config.EnvFrom) ||
		!reflect.DeepEqual(got.Resources.Requests, config.Resources.Requests) || !reflect.DeepEqual(got.Resources.Limits, config.Resources.Limits) {
		t.Fatalf("apply fields differ from the existing container: %s", data)
	}
	(*c.Resources.Requests)[corev1.ResourceCPU] = resource.MustParse("1")
	if config.Resources.Requests.Cpu().MilliValue() != 50 {
		t.Fatal("apply configuration shares the Agent's request map")
	}
	defaults := agentContainer(agentsv1alpha1.AgentRuntime{})
	if defaults.Resources != nil || defaults.Env != nil || defaults.EnvFrom != nil || *defaults.Ports[0].ContainerPort != 8080 {
		t.Fatal("expected default port and omitted optional fields")
	}
}
