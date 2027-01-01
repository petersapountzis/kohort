package admission_test

import (
	"bytes"
	"os"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

const (
	updateVerb = "update"
	username   = "submitter"
	protected  = "engineering"
	unlabelled = "sandbox"
	timeout    = 10 * time.Second
	interval   = 100 * time.Millisecond
)

func setupPolicy(t *testing.T, filename, label string, rules []rbacv1.PolicyRule) (client.Client, client.Client) {
	t.Helper()
	g := NewWithT(t)
	ctx := t.Context()
	env := &envtest.Environment{
		UseExistingCluster:    new(false),
		CRDDirectoryPaths:     []string{"../../config/crd/bases"},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	g.Expect(err).NotTo(HaveOccurred())
	t.Cleanup(func() { g.Expect(env.Stop()).To(Succeed()) })

	options := client.Options{Scheme: runtime.NewScheme()}
	g.Expect(clientgoscheme.AddToScheme(options.Scheme)).To(Succeed())
	g.Expect(api.AddToScheme(options.Scheme)).To(Succeed())
	admin, err := client.New(cfg, options)
	g.Expect(err).NotTo(HaveOccurred())
	user, err := env.AddUser(envtest.User{Name: username}, nil)
	g.Expect(err).NotTo(HaveOccurred())
	caller, err := client.New(user.Config(), options)
	g.Expect(err).NotTo(HaveOccurred())

	data, err := os.ReadFile("../../config/admission/" + filename)
	g.Expect(err).NotTo(HaveOccurred())
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	for _, obj := range []client.Object{&admissionv1.ValidatingAdmissionPolicy{}, &admissionv1.ValidatingAdmissionPolicyBinding{}} {
		g.Expect(decoder.Decode(obj)).To(Succeed())
		g.Expect(admin.Create(ctx, obj)).To(Succeed())
	}

	for _, namespace := range []string{protected, unlabelled} {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
		if namespace == protected {
			ns.Labels = map[string]string{"agents.kohort.dev/" + label: "enforced"}
		}
		g.Expect(admin.Create(ctx, ns)).To(Succeed())
		metadata := metav1.ObjectMeta{Name: username, Namespace: namespace}
		g.Expect(admin.Create(ctx, &rbacv1.Role{
			ObjectMeta: metadata,
			Rules:      rules,
		})).To(Succeed())
		g.Expect(admin.Create(ctx, &rbacv1.RoleBinding{
			ObjectMeta: metadata,
			Subjects:   []rbacv1.Subject{{Kind: rbacv1.UserKind, Name: username}},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: username},
		})).To(Succeed())
	}

	return admin, caller
}

func TestAgentRunInvoke(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	const reviewer = "reviewer"
	group := []string{api.SchemeGroupVersion.Group}
	admin, caller := setupPolicy(t, "agentrun-invoke.yaml", "invocation-policy", []rbacv1.PolicyRule{
		{APIGroups: group, Resources: []string{"agentruns"}, Verbs: []string{"create"}},
		{APIGroups: group, Resources: []string{"agentruns/status"}, Verbs: []string{updateVerb}},
	})

	run := func(namespace, target string) *api.AgentRun {
		return &api.AgentRun{
			ObjectMeta: metav1.ObjectMeta{Name: "sample", Namespace: namespace},
			Spec:       api.AgentRunSpec{AgentRef: api.AgentReference{Name: target}},
		}
	}
	// Wait for RBAC and admission caches without creating a run during propagation.
	g.Eventually(func() error {
		return caller.Create(ctx, run(protected, reviewer), client.DryRunAll)
	}, timeout, interval).Should(MatchError(ContainSubstring("Missing invoke permission")))
	g.Expect(apierrors.IsForbidden(caller.Create(ctx, run(protected, reviewer)))).To(BeTrue())
	g.Expect(caller.Create(ctx, run(unlabelled, reviewer))).To(Succeed())

	// A status writer doesn't need invoke permission on a preexisting run.
	existing := run(protected, "deployer")
	existing.Name = "existing"
	g.Expect(admin.Create(ctx, existing)).To(Succeed())
	existing.Status.Phase = api.RunRunning
	g.Expect(caller.Status().Update(ctx, existing)).To(Succeed())

	var role rbacv1.Role
	g.Expect(admin.Get(ctx, client.ObjectKey{Namespace: protected, Name: username}, &role)).To(Succeed())
	role.Rules = append(role.Rules, rbacv1.PolicyRule{
		APIGroups: group, Resources: []string{"agents"}, ResourceNames: []string{reviewer}, Verbs: []string{"invoke"},
	})
	g.Expect(admin.Update(ctx, &role)).To(Succeed())
	g.Eventually(func() error {
		return caller.Create(ctx, run(protected, reviewer))
	}, timeout, interval).Should(Succeed())
	denied := run(protected, "deployer")
	denied.Name = "other"
	g.Expect(apierrors.IsForbidden(caller.Create(ctx, denied))).To(BeTrue())
	g.Expect(apierrors.IsNotFound(admin.Get(ctx, client.ObjectKeyFromObject(denied), &api.AgentRun{}))).To(BeTrue())
}
