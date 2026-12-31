package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

var _ = Describe("AgentRun API", func() {
	It("defaults execution limits, retains typed values and freezes the submitted spec", func() {
		run := &api.AgentRun{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "admission-", Namespace: metav1.NamespaceDefault},
			Spec: api.AgentRunSpec{
				AgentRef:   api.AgentReference{Name: "reviewer"},
				Parameters: map[string]apiextensionsv1.JSON{"lineLimit": scalar("42"), "draft": scalar("false")},
			},
		}
		Expect(k8sClient.Create(ctx, run)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, run)).To(Succeed()) })
		Expect(run.Spec.TimeoutSeconds).To(Equal(int64(600)))
		Expect(run.Spec.TTLSecondsAfterFinished).To(HaveValue(Equal(int32(300))))
		Expect(run.Spec.Parameters["draft"]).To(Equal(scalar("false")))
		changed := run.DeepCopy()
		changed.Spec.Parameters["lineLimit"] = scalar("43")
		Expect(apierrors.IsInvalid(k8sClient.Update(ctx, changed))).To(BeTrue())
		changed = run.DeepCopy()
		changed.Spec.AgentRef.Name = "other"
		Expect(apierrors.IsInvalid(k8sClient.Update(ctx, changed))).To(BeTrue())
	})
})
