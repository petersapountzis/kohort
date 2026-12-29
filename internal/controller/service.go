package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	agentsv1alpha1 "github.com/petersapountzis/kohort/api/v1alpha1"
)

func (r *AgentReconciler) reconcileService(ctx context.Context, agent *agentsv1alpha1.Agent) (*corev1.Service, error) {
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace}}
	result, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		if svc.ResourceVersion != "" && !metav1.IsControlledBy(svc, agent) {
			return fmt.Errorf("service %s/%s is not controlled by Agent UID %s", svc.Namespace, svc.Name, agent.UID)
		}
		if !svc.DeletionTimestamp.IsZero() {
			return nil
		}
		if err := ctrl.SetControllerReference(agent, svc, r.Scheme); err != nil {
			return err
		}

		// Preserve the allocated ClusterIP and other API-server defaults.
		svc.Spec.Type = corev1.ServiceTypeClusterIP
		svc.Spec.Selector = agentSelector(agent)
		svc.Spec.Ports = []corev1.ServicePort{{
			Name:       httpPortName,
			Protocol:   corev1.ProtocolTCP,
			Port:       80,
			TargetPort: intstr.FromString(httpPortName),
		}}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if result != controllerutil.OperationResultNone {
		logf.FromContext(ctx).Info("Reconciled Service", "service", svc.Name, "operation", result)
	}
	return svc, nil
}
