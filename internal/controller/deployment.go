package controller

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
					Containers: []corev1.Container{agentContainer(agent.Spec.Runtime)},
				},
			},
		},
	}
}

func agentContainer(runtime agentsv1alpha1.AgentRuntime) corev1.Container {
	return corev1.Container{
		Name:  "agent",
		Image: runtime.Image,
		Ports: []corev1.ContainerPort{
			{Name: httpPortName, ContainerPort: ptr.Deref(runtime.Port, 8080)},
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
	for i := range pod.Containers {
		container := &pod.Containers[i]
		if container.Name != want.Name {
			continue
		}
		if container.Image != want.Image {
			container.Image = want.Image
			changed = true
		}

		httpPort := want.Ports[0]
		for j := range container.Ports {
			port := &container.Ports[j]
			if port.Name != httpPort.Name {
				continue
			}
			if port.ContainerPort != httpPort.ContainerPort {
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

func (r *AgentReconciler) reconcileDeployment(ctx context.Context, agent *agentsv1alpha1.Agent) error {
	log := logf.FromContext(ctx)
	key := client.ObjectKeyFromObject(agent)
	var existing appsv1.Deployment
	err := r.Get(ctx, key, &existing)
	if err == nil {
		if !metav1.IsControlledBy(&existing, agent) {
			return fmt.Errorf("deployment %s is not controlled by Agent UID %s", key, agent.UID)
		}

		if !existing.DeletionTimestamp.IsZero() {
			return nil
		}
		if syncDeploymentSpec(&existing.Spec, &agent.Spec) {
			if err := r.Update(ctx, &existing); err != nil {
				return err
			}
			log.Info("Updated Deployment", "deployment", existing.Name)
		}
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return err
	}

	deployment := deploymentForAgent(agent)
	if err := ctrl.SetControllerReference(
		agent,
		deployment,
		r.Scheme,
	); err != nil {
		return err
	}
	if err := r.Create(ctx, deployment); err != nil {
		// A stale cache or concurrent creation can produce AlreadyExists.
		// Retry through the normal error path so ownership is checked again.
		return err
	}
	log.Info("Created Deployment", "deployment", deployment.Name)
	return nil
}
