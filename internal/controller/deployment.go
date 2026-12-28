package controller

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1alpha1 "github.com/petersapountzis/kohort/api/v1alpha1"
)

func deploymentForAgent(
	agent *agentsv1alpha1.Agent,
) *appsv1.Deployment {
	// Shim translation layer between Agent API and k8s Deployment API
	labels := map[string]string{
		"agents.kohort.dev/name": agent.Name,
	}

	port := int32(8080)
	if agent.Spec.Runtime.Port != nil {
		port = *agent.Spec.Runtime.Port
	}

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
					Containers: []corev1.Container{
						{
							Name:  "agent",
							Image: agent.Spec.Runtime.Image,
							Ports: []corev1.ContainerPort{
								{Name: "http", ContainerPort: port},
							},
						},
					},
				},
			},
		},
	}
}
