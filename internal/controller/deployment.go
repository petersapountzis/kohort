package controller

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	agentsv1alpha1 "github.com/petersapountzis/kohort/api/v1alpha1"
)

const httpPortName = "http"

func agentSelector(agent *agentsv1alpha1.Agent) map[string]string {
	return map[string]string{"agents.kohort.dev/name": agent.Name}
}

func deploymentForAgent(
	agent *agentsv1alpha1.Agent,
) *appsv1.Deployment {
	labels := agentSelector(agent)

	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agent.Name,
			Namespace: agent.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: agent.Spec.Replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: labels,
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					AutomountServiceAccountToken: new(false),
					Containers:                   []corev1.Container{agentContainer(agent.Spec.Runtime)},
				},
			},
		},
	}
}

func agentContainer(runtime agentsv1alpha1.AgentRuntime) corev1.Container {
	config := runtime.DeepCopy()
	var resources corev1.ResourceRequirements
	if config.Resources != nil {
		resources.Requests = config.Resources.Requests
		resources.Limits = config.Resources.Limits
	}
	return corev1.Container{
		Resources: resources,
		Name:      "agent",
		Image:     config.Image,
		Env:       config.Env,
		EnvFrom:   config.EnvFrom,
		ReadinessProbe: &corev1.Probe{
			ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromString(httpPortName)}},
			PeriodSeconds: 2,
		},
		Ports: []corev1.ContainerPort{
			{Name: httpPortName, Protocol: corev1.ProtocolTCP, ContainerPort: ptr.Deref(config.Port, 8080)},
		},
	}
}

// syncDeploymentSpec changes only the fields Kohort manages and reports whether a write is needed.
func syncDeploymentSpec(spec *appsv1.DeploymentSpec, desired *agentsv1alpha1.AgentSpec) bool {
	changed := false
	replicas := ptr.Deref(desired.Replicas, 1)
	if ptr.Deref(spec.Replicas, 1) != replicas {
		spec.Replicas = new(replicas)
		changed = true
	}

	want := agentContainer(desired.Runtime)
	pod := &spec.Template.Spec
	if ptr.Deref(pod.AutomountServiceAccountToken, true) {
		pod.AutomountServiceAccountToken = new(false)
		changed = true
	}
	for i := range pod.Containers {
		container := &pod.Containers[i]
		if container.Name != want.Name {
			continue
		}
		if container.Image != want.Image {
			container.Image = want.Image
			changed = true
		}

		// Compare quantities by value (1 CPU equals 1000m). Leave claims alone.
		if !equality.Semantic.DeepEqual(container.Resources.Requests, want.Resources.Requests) ||
			!equality.Semantic.DeepEqual(container.Resources.Limits, want.Resources.Limits) {
			container.Resources.Requests = want.Resources.Requests
			container.Resources.Limits = want.Resources.Limits
			changed = true
		}

		if !equality.Semantic.DeepEqual(container.Env, want.Env) ||
			!equality.Semantic.DeepEqual(container.EnvFrom, want.EnvFrom) {
			container.Env = want.Env
			container.EnvFrom = want.EnvFrom
			changed = true
		}

		// Keep more specific application probes supplied by the workload.
		if container.ReadinessProbe == nil {
			container.ReadinessProbe = want.ReadinessProbe
			changed = true
		}
		httpPort := want.Ports[0]
		for j := range container.Ports {
			port := &container.Ports[j]
			if port.Name != httpPort.Name {
				continue
			}
			if port.ContainerPort != httpPort.ContainerPort || port.Protocol != httpPort.Protocol {
				port.Protocol = httpPort.Protocol
				port.ContainerPort = httpPort.ContainerPort
				changed = true
			}
			return changed
		}
		container.Ports = append(container.Ports, httpPort)
		return true
	}
	pod.Containers = append(pod.Containers, want)
	return true
}

func (r *AgentReconciler) reconcileDeployment(ctx context.Context, agent *agentsv1alpha1.Agent) (*appsv1.Deployment, error) {
	log := logf.FromContext(ctx)
	key := client.ObjectKeyFromObject(agent)
	var existing appsv1.Deployment
	err := r.Get(ctx, key, &existing)
	if err == nil {
		if !metav1.IsControlledBy(&existing, agent) {
			return nil, fmt.Errorf("deployment %s is not controlled by Agent UID %s", key, agent.UID)
		}

		if !existing.DeletionTimestamp.IsZero() {
			return &existing, nil
		}
		if syncDeploymentSpec(&existing.Spec, &agent.Spec) {
			if err := r.Update(ctx, &existing); err != nil {
				return nil, err
			}
			log.Info("Updated Deployment", "deployment", existing.Name)
		}
		return &existing, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, err
	}

	deployment := deploymentForAgent(agent)
	if err := ctrl.SetControllerReference(
		agent,
		deployment,
		r.Scheme,
	); err != nil {
		return nil, err
	}
	if err := r.Create(ctx, deployment); err != nil {
		// A stale cache or concurrent creation can produce AlreadyExists.
		// Retry through the normal error path so ownership is checked again.
		return nil, err
	}
	log.Info("Created Deployment", "deployment", deployment.Name)
	return deployment, nil
}
