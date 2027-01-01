package admission_test

import (
	"fmt"
	"slices"
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

func TestAgentCredentials(t *testing.T) {
	const privateSecret = "private"
	g := NewWithT(t)
	ctx := t.Context()
	group := []string{api.SchemeGroupVersion.Group}
	allowed := make([]string, 26)
	for i := range allowed {
		allowed[i] = fmt.Sprintf("allowed-%d", i)
	}
	admin, caller := setupPolicy(t, "agent-credentials.yaml", "credential-policy", []rbacv1.PolicyRule{
		{APIGroups: group, Resources: []string{"agents"}, Verbs: []string{"create", updateVerb}},
		{APIGroups: group, Resources: []string{"agents/status"}, Verbs: []string{updateVerb}},
		{APIGroups: []string{""}, Resources: []string{"serviceaccounts"}, ResourceNames: []string{"reviewer"}, Verbs: []string{"use"}},
		{APIGroups: []string{""}, Resources: []string{"secrets"}, ResourceNames: allowed, Verbs: []string{"use"}},
	})
	agent := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: protected},
		Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "worker:v1"}},
	}
	// The controller selects "default" even when API token automount is disabled.
	g.Eventually(func() error {
		return caller.Create(ctx, agent.DeepCopy(), client.DryRunAll)
	}, timeout, interval).Should(MatchError(ContainSubstring("Missing use permission on the Agent ServiceAccount")))
	g.Expect(apierrors.IsForbidden(caller.Create(ctx, agent.DeepCopy()))).To(BeTrue())
	agent.Spec.ServiceAccountName = "reviewer"
	g.Expect(caller.Create(ctx, agent.DeepCopy(), client.DryRunAll)).To(Succeed())
	for _, account := range []string{"default", "another"} {
		a := agent.DeepCopy()
		a.Spec.ServiceAccountName = account
		g.Expect(apierrors.IsForbidden(caller.Create(ctx, a))).To(BeTrue(), account)
	}
	var secret corev1.Secret
	g.Expect(apierrors.IsForbidden(caller.Get(ctx, client.ObjectKey{Namespace: protected, Name: allowed[0]}, &secret))).To(BeTrue())

	t.Run("checks every Secret source on creation and update", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		ref := func(name string) corev1.LocalObjectReference { return corev1.LocalObjectReference{Name: name} }
		a := agent.DeepCopy()
		a.Spec.Execution.Mode = api.ExecutionOnDemand
		a.Spec.Sandbox = &api.SandboxSpec{RuntimeClassName: "gvisor"}
		a.Spec.Runtime.Env = []corev1.EnvVar{
			{Name: "MODE", Value: "test"},
			{Name: "ACCESS", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: ref(allowed[0]), Key: "token", Optional: new(true),
			}}},
		}
		a.Spec.Runtime.EnvFrom = []corev1.EnvFromSource{
			{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: ref("config")}},
			{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: ref(allowed[1])}},
		}
		a.Spec.Runtime.Files = []api.FileMount{
			{MountPath: "/run/keys", SecretRef: &api.FileSource{Name: allowed[2]}},
			{MountPath: "/run/mixed", Sources: []api.FileProjection{
				{ConfigMapRef: &api.FileSource{Name: "config"}},
				{SecretRef: &api.FileSource{Name: allowed[3], Items: []api.FileItem{{Key: "access", Path: "github/token"}}}},
			}},
		}
		change := []func(*api.AgentRuntime){
			func(r *api.AgentRuntime) { r.Env[1].ValueFrom.SecretKeyRef.Name = privateSecret },
			func(r *api.AgentRuntime) { r.EnvFrom[1].SecretRef.Name = privateSecret },
			func(r *api.AgentRuntime) { r.Files[0].SecretRef.Name = privateSecret },
			func(r *api.AgentRuntime) { r.Files[1].Sources[1].SecretRef.Name = privateSecret },
		}
		for i, deny := range change {
			b := a.DeepCopy()
			deny(&b.Spec.Runtime)
			err := caller.Create(ctx, b, client.DryRunAll)
			g.Expect(apierrors.IsForbidden(err)).To(BeTrue(), "source %d: %v", i, err)
			g.Expect(err).To(MatchError(ContainSubstring("Missing use permission on a referenced Secret")))
		}
		g.Expect(caller.Create(ctx, a)).To(Succeed())
		for i, deny := range change {
			b := a.DeepCopy()
			deny(&b.Spec.Runtime)
			err := caller.Update(ctx, b)
			g.Expect(apierrors.IsForbidden(err)).To(BeTrue(), "source %d: %v", i, err)
		}
		b := a.DeepCopy()
		b.Spec.ServiceAccountName = ""
		g.Expect(apierrors.IsForbidden(caller.Update(ctx, b))).To(BeTrue())
		a.Spec.Runtime.Image = "worker:v2"
		g.Expect(caller.Update(ctx, a)).To(Succeed())
	})

	t.Run("checks all distinct names within the API server budget", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		a := agent.DeepCopy()
		a.Name = "many"
		files := api.FileMount{MountPath: "/run/mixed"}
		for _, name := range append(slices.Clone(allowed), allowed[0]) {
			files.Sources = append(files.Sources, api.FileProjection{SecretRef: &api.FileSource{Name: name}})
		}
		a.Spec.Runtime.Files = []api.FileMount{files}
		g.Expect(caller.Create(ctx, a.DeepCopy(), client.DryRunAll)).To(Succeed())
		// Exercise each authorization position, including the last pair.
		for i := range allowed {
			b := a.DeepCopy()
			b.Spec.Runtime.Files[0].Sources = b.Spec.Runtime.Files[0].Sources[:len(allowed)]
			b.Spec.Runtime.Files[0].Sources[i].SecretRef.Name = privateSecret
			err := caller.Create(ctx, b, client.DryRunAll)
			g.Expect(err).To(MatchError(ContainSubstring("Missing use permission on a referenced Secret")), "index %d", i)
		}
		a.Spec.Runtime.Files[0].Sources[len(allowed)].SecretRef.Name = "extra"
		g.Expect(admin.Create(ctx, a, client.DryRunAll)).To(MatchError(ContainSubstring("at most 26 distinct Secrets")))
	})

	t.Run("image changes require access to existing credentials but status updates do not", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		for _, kind := range []string{"secret", "account"} {
			a := agent.DeepCopy()
			a.Name = kind
			if kind == "secret" {
				a.Spec.Runtime.Files = []api.FileMount{{MountPath: "/run/keys", SecretRef: &api.FileSource{Name: privateSecret}}}
			} else {
				a.Spec.ServiceAccountName = "another"
			}
			other := a.DeepCopy()
			other.Namespace = unlabelled
			g.Expect(caller.Create(ctx, other)).To(Succeed())
			g.Expect(admin.Create(ctx, a)).To(Succeed())
			a.Status.ObservedGeneration = a.Generation
			g.Expect(caller.Status().Update(ctx, a)).To(Succeed())
			a.Spec.Runtime.Image = "worker:v2"
			g.Expect(apierrors.IsForbidden(caller.Update(ctx, a))).To(BeTrue())
			var stored api.Agent
			g.Expect(admin.Get(ctx, client.ObjectKeyFromObject(a), &stored)).To(Succeed())
			g.Expect(stored.Spec.Runtime.Image).To(Equal("worker:v1"))
		}
	})
}
