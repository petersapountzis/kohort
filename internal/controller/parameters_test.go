package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
	"github.com/petersapountzis/kohort/internal/parameters"
)

const (
	prNumberParam = "prNumber"
	reviewCommand = "review"
)

func scalar(s string) apiextensionsv1.JSON { return apiextensionsv1.JSON{Raw: []byte(s)} }

func reviewSpec() api.AgentSpec {
	return api.AgentSpec{
		Execution: api.ExecutionSpec{Mode: api.ExecutionOnDemand},
		Parameters: []api.Parameter{
			{Name: "repo", Type: "string", Required: true},
			{Name: prNumberParam, Type: "integer", Required: true},
			{Name: "notes", Type: "string", Default: new(scalar(`"Check tests"`))},
			{Name: "strict", Type: "boolean", Default: new(scalar("false"))},
		},
		Runtime: api.AgentRuntime{
			Image: "example.invalid/review:v1",
			Env: []corev1.EnvVar{
				{Name: "TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "credentials"}, Key: "token"}}},
				{Name: "REVIEW", Value: "${repo}#${prNumber}: ${notes}"},
			},
			Args: []string{reviewCommand, "${repo}", "${prNumber}", "--strict=${strict}"},
		},
		Discovery: &api.DiscoverySpec{Static: &api.CardDefinition{
			Description: "Review a pull request", Skills: []api.AgentSkill{{ID: "review-code", Name: "Review code"}},
		}},
	}
}

var _ = Describe("OnDemand templates", func() {
	It("registers an idle definition without compute and rejects live discovery", func() {
		agent := &api.Agent{ObjectMeta: metav1.ObjectMeta{GenerateName: "template-", Namespace: metav1.NamespaceDefault}, Spec: reviewSpec()}
		invalid := agent.DeepCopy()
		invalid.Spec.Discovery = &api.DiscoverySpec{Protocol: "A2A"}
		Expect(apierrors.IsInvalid(k8sClient.Create(ctx, invalid))).To(BeTrue())
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, agent)).To(Succeed()) })
		key := client.ObjectKeyFromObject(agent)
		r := AgentReconciler{Client: k8sClient, APIReader: k8sClient, Scheme: k8sClient.Scheme()}
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		Expect(agent.Status.ObservedGeneration).To(Equal(agent.Generation))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &appsv1.Deployment{}))).To(BeTrue())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &corev1.Service{}))).To(BeTrue())
	})
	It("rejects malformed, unused or incorrectly defaulted parameters", func() {
		spec := reviewSpec()
		spec.Runtime.Args = append(spec.Runtime.Args, "${oops")
		Expect(parameters.Validate(&spec)).To(HaveOccurred())
		spec = reviewSpec()
		spec.Parameters[3].Default = new(scalar(`"false"`))
		Expect(parameters.Validate(&spec)).To(HaveOccurred())
		spec = reviewSpec()
		spec.Runtime.Args = nil
		Expect(parameters.Validate(&spec)).To(HaveOccurred())
	})
	It("validates scalar types, rejects unknown names, and never expands caller values twice", func() {
		agent := &api.Agent{Spec: reviewSpec()}
		params := map[string]apiextensionsv1.JSON{prNumberParam: scalar("42")}
		params["repo"] = scalar(`"$(TOKEN) ${notes} with spaces"`)
		params["strict"] = scalar("true")
		runtime, err := parameters.Render(&agent.Spec, params)
		Expect(err).NotTo(HaveOccurred())
		Expect(runtime.Args).To(Equal([]string{reviewCommand, "$$(TOKEN) $${notes} with spaces", "42", "--strict=true"}))
		Expect(runtime.Env[1].Value).To(Equal("$$(TOKEN) $${notes} with spaces#42: Check tests"))
		Expect(runtime.Env[0].ValueFrom.SecretKeyRef.Name).To(Equal("credentials"))
		Expect(agent.Spec.Runtime.Args[1]).To(Equal("${repo}"))
		for _, v := range []string{`"42"`, "null", "1.5", "true", "[]", "{}"} {
			params[prNumberParam] = scalar(v)
			_, err = parameters.Render(&agent.Spec, params)
			Expect(err).To(HaveOccurred(), v)
		}
		delete(params, prNumberParam)
		_, err = parameters.Render(&agent.Spec, params)
		Expect(err).To(HaveOccurred())
		params[prNumberParam] = scalar("1")
		params["image"] = scalar(`"bad"`)
		_, err = parameters.Render(&agent.Spec, params)
		Expect(err).To(HaveOccurred())
		agent.Spec.Runtime.Args = append(agent.Spec.Runtime.Args, "${missing}")
		Expect(parameters.Validate(&agent.Spec)).To(HaveOccurred())
	})

})
