package controller

import (
	"context"
	"maps"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

const (
	testCredentialsDir   = "/run/credentials"
	testCredentialSecret = "reviewer-credentials"
	testCredentialKey    = "access-token"
	testTokenFile        = "token"
)

var _ = Describe("Agent API", func() {
	It("rejects names that cannot be used for the Agent Service", func() {
		for _, name := range []string{"bad.name", "1agent", strings.Repeat("a", 64)} {
			a := &api.Agent{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: metav1.NamespaceDefault},
				Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "echo:v1"}},
			}
			Expect(errors.IsInvalid(k8sClient.Create(ctx, a))).To(BeTrue(), name)
		}
	})

	It("requires an explicit valid RuntimeClass when sandboxing is requested", func() {
		a := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "isolated-", Namespace: metav1.NamespaceDefault},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "isolated:v1"}, Sandbox: &api.SandboxSpec{}},
		}
		for _, invalid := range []string{"", "Bad Name", "a..b", strings.Repeat("k", 254)} {
			a.Spec.Sandbox.RuntimeClassName = invalid
			Expect(errors.IsInvalid(k8sClient.Create(ctx, a))).To(BeTrue(), invalid)
		}
		a.Spec.Sandbox.RuntimeClassName = "kata-qemu"
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		Expect(a.Spec.Sandbox.RuntimeClassName).To(Equal("kata-qemu"))
	})

	It("allows Agents to opt into A2A discovery and opt back out", func() {
		a := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "discovery-", Namespace: metav1.NamespaceDefault},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "example.invalid/discovery:v1"}},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		Expect(a.Spec.Discovery).To(BeNil())

		for _, protocol := range []string{"", "unsupported"} {
			a.Spec.Discovery = &api.DiscoverySpec{Protocol: protocol}
			Expect(errors.IsInvalid(k8sClient.Update(ctx, a))).To(BeTrue())
		}

		discovery := &api.DiscoverySpec{Protocol: "A2A"}
		a.Spec.Discovery = discovery
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Expect(a.Spec.Discovery).To(Equal(discovery))

		a.Spec.Discovery = nil
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Expect(a.Spec.Discovery).To(BeNil())
	})

	It("distinguishes omitted security from inline settings and preserves explicit false", func() {
		a := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "security-", Namespace: metav1.NamespaceDefault},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "example.invalid/runtime:v1"}},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		Expect(a.Spec.Security).To(BeNil())

		a.Spec.Security = &api.SecuritySpec{}
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Expect(a.Spec.Security.ReadOnlyRootFilesystem).To(HaveValue(BeTrue()))
		Expect(a.Spec.Security.RunAsUser).To(BeNil())

		a.Spec.Security.RunAsUser = new(int64(1000))
		a.Spec.Security.ReadOnlyRootFilesystem = new(false)
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Expect(a.Spec.Security.ReadOnlyRootFilesystem).To(HaveValue(BeFalse()))
		Expect(a.Spec.Security.RunAsUser).To(HaveValue(Equal(int64(1000))))

		for _, uid := range []int64{-1, 0, 4294967295} {
			a.Spec.Security.RunAsUser = new(uid)
			Expect(errors.IsInvalid(k8sClient.Update(ctx, a))).To(BeTrue(), "UID %d", uid)
		}
	})

	It("validates egress modes and their TCP destinations", func() {
		a := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "egress-", Namespace: metav1.NamespaceDefault},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "echo:v1"}, Security: &api.SecuritySpec{}},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		Expect(a.Spec.Security.Egress).To(BeNil())

		domain := api.EgressRule{Domain: "api.example.com", Port: 443}
		network := api.EgressRule{CIDR: "192.0.2.0/24", Port: 8443}
		for _, spec := range []api.EgressSpec{
			{Mode: api.EgressAllowAll},
			{Mode: api.EgressDenyAll},
			{Mode: api.EgressAllowList, Allow: []api.EgressRule{domain, network, {CIDR: "2001:db8::/32", Port: 443}}},
		} {
			a.Spec.Security.Egress = &spec
			Expect(k8sClient.Update(ctx, a)).To(Succeed())
			Expect(a.Spec.Security.Egress).To(Equal(&spec))
		}

		for _, tls := range []bool{true, false} {
			a.Spec.Security.Egress.Allow[0].TLS = &tls
			Expect(k8sClient.Update(ctx, a)).To(Succeed())
			Expect(a.Spec.Security.Egress.Allow[0].TLS).To(HaveValue(Equal(tls)))
			Expect(a.Spec.Security.Egress.Allow[1].TLS).To(BeNil())
		}

		reject := func(mode api.EgressMode, rules ...api.EgressRule) {
			GinkgoHelper()
			a.Spec.Security.Egress = &api.EgressSpec{Mode: mode, Allow: rules}
			Expect(errors.IsInvalid(k8sClient.Update(ctx, a))).To(BeTrue(), "%s %v", mode, rules)
		}
		reject("unknown")
		reject(api.EgressAllowAll, domain)
		reject(api.EgressDenyAll, network)
		reject(api.EgressAllowList)
		for _, rule := range []api.EgressRule{
			{CIDR: network.CIDR, Port: 443, TLS: new(true)},
			{CIDR: network.CIDR, Port: 443, TLS: new(false)},
			{Port: 443}, {Domain: domain.Domain, CIDR: network.CIDR, Port: 443},
			{Domain: "*.example.com", Port: 443}, {Domain: "192.0.2.1", Port: 443},
			{CIDR: "192.0.2.0/33", Port: 443}, {Domain: domain.Domain}, {CIDR: network.CIDR, Port: 65536},
		} {
			reject(api.EgressAllowList, rule)
		}
	})

	DescribeTable("validates a local ServiceAccount reference", func(name string, valid bool) {
		a := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "identity-", Namespace: metav1.NamespaceDefault},
			Spec: api.AgentSpec{
				Runtime:            api.AgentRuntime{Image: "example.invalid/identity:v1"},
				ServiceAccountName: name,
			},
		}
		err := k8sClient.Create(ctx, a)
		if err == nil {
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		}
		if !valid {
			Expect(errors.IsInvalid(err)).To(BeTrue(), "expected admission failure, got %v", err)
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(a.Spec.ServiceAccountName).To(Equal(name))
		Expect(a.Spec.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
	},
		Entry("allows omission", "", true),
		Entry("allows a DNS subdomain", "research.reader-v1", true),
		Entry("rejects a namespace prefix", "other/reader", false),
		Entry("rejects invalid characters", "Agent_Reader", false),
		Entry("rejects names over 253 characters", strings.Repeat("a", 254), false),
	)

	const (
		workspaceKey = "workspace"
		sizeKey      = "sizeLimit"
		mountsKey    = "persistentMounts"
	)
	mount := func(claim, path string) any { return map[string]any{"claimName": claim, "mountPath": path} }
	storage := func(path string) map[string]any {
		return map[string]any{mountsKey: []any{mount("research.data", path)}}
	}
	scratch := func(limit any) map[string]any { return map[string]any{workspaceKey: map[string]any{sizeKey: limit}} }
	DescribeTable("validates storage at admission", func(fields map[string]any, valid bool) {
		spec := map[string]any{"runtime": map[string]any{"image": "workspace:v1"}}
		maps.Copy(spec, fields)
		a := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": api.SchemeGroupVersion.String(), "kind": "Agent",
			"metadata": map[string]any{"generateName": "workspace-", "namespace": metav1.NamespaceDefault},
			"spec":     spec,
		}}
		err := k8sClient.Create(ctx, a)
		if err == nil {
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		}
		if !valid {
			Expect(errors.IsInvalid(err)).To(BeTrue(), "expected an admission error, got %v", err)
			return
		}
		Expect(err).NotTo(HaveOccurred())
		got, found, err := unstructured.NestedMap(a.Object, "spec", workspaceKey)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		want := map[string]any{"enabled": true, sizeKey: "1Gi"}
		if cfg, ok := fields[workspaceKey].(map[string]any); ok {
			maps.Copy(want, cfg)
		}
		Expect(got).To(Equal(want))
	},
		Entry("defaults omitted workspace", map[string]any{}, true),
		Entry("accepts custom scratch", scratch("5Gi"), true),
		Entry("accepts bytes", scratch(int64(4096)), true),
		Entry("rejects zero", scratch("0"), false),
		Entry("rejects negative limits", scratch("-1Gi"), false),
		Entry("rejects invalid quantities", scratch("5GB"), false),
		Entry("accepts absolute paths", storage("/root/.cache"), true),
		Entry("rejects duplicate paths", map[string]any{mountsKey: []any{mount("one", "/shared"), mount("two", "/shared")}}, false),
		Entry("rejects namespaced claims", map[string]any{mountsKey: []any{mount("other/data", "/data")}}, false),
		Entry("rejects missing claim names", map[string]any{mountsKey: []any{map[string]any{"mountPath": "/files"}}}, false),
		Entry("rejects relative paths", storage("data"), false),
		Entry("rejects parent segments", storage("/tmp/../data"), false),
		Entry("rejects dot segments", storage("/./data"), false),
		Entry("rejects repeated separators", storage("/tmp//data"), false),
		Entry("rejects shadowing scratch", storage("/workspace"), false),
		Entry("allows replacing disabled scratch", map[string]any{workspaceKey: map[string]any{"enabled": false},
			mountsKey: []any{mount("data", "/workspace")}}, true),
	)

	const configDir = "/etc/agent/config"
	configSource := &api.FileSource{Name: "agent-settings"}
	secretSource := &api.FileSource{Name: "credentials"}
	configMount := api.FileMount{MountPath: configDir, ConfigMapRef: configSource}
	selected := func(items ...api.FileItem) api.FileMount {
		return api.FileMount{MountPath: testCredentialsDir, SecretRef: &api.FileSource{Name: secretSource.Name, Items: items}}
	}
	DescribeTable("validates read-only file mounts", func(valid bool, files ...api.FileMount) {
		a := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "files-", Namespace: metav1.NamespaceDefault},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "files:v1", Files: files}},
		}
		err := k8sClient.Create(ctx, a)
		if err == nil {
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		}
		if !valid {
			Expect(errors.IsInvalid(err)).To(BeTrue(), "expected admission failure, got %v", err)
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(a.Spec.Runtime.Files).To(Equal(files))
	},
		Entry("accepts a selected key in a subdirectory", true, selected(api.FileItem{Key: ".token", Path: "github/.token"})),
		Entry("rejects an explicitly empty selection", false, selected([]api.FileItem{}...)),
		Entry("rejects an empty key", false, selected(api.FileItem{Path: testTokenFile})),
		Entry("rejects a key with a separator", false, selected(api.FileItem{Key: "creds/token", Path: testTokenFile})),
		Entry("rejects an empty output path", false, selected(api.FileItem{Key: testTokenFile})),
		Entry("rejects an absolute output path", false, selected(api.FileItem{Key: testTokenFile, Path: "/token"})),
		Entry("rejects parent segments in output paths", false, selected(api.FileItem{Key: testTokenFile, Path: "auth/../token"})),
		Entry("rejects dot segments in output paths", false, selected(api.FileItem{Key: testTokenFile, Path: "./token"})),
		Entry("rejects empty segments in output paths", false, selected(api.FileItem{Key: testTokenFile, Path: "a//b"})),
		Entry("rejects reserved output paths", false, selected(api.FileItem{Key: testTokenFile, Path: "..data/token"})),
		Entry("rejects null bytes in output paths", false, selected(api.FileItem{Key: testTokenFile, Path: "a\x00b"})),
		Entry("accepts ordered projections", true, api.FileMount{MountPath: configDir, Sources: []api.FileProjection{
			{SecretRef: secretSource}, {ConfigMapRef: configSource},
		}}),
		Entry("rejects mixed shorthand and projections", false, api.FileMount{MountPath: configDir, ConfigMapRef: configSource,
			Sources: []api.FileProjection{{SecretRef: secretSource}}}),
		Entry("rejects ambiguous projection entries", false, api.FileMount{MountPath: configDir,
			Sources: []api.FileProjection{{ConfigMapRef: configSource, SecretRef: secretSource}}}),
		Entry("rejects empty projection entries", false, api.FileMount{MountPath: configDir, Sources: []api.FileProjection{{}}}),
		Entry("accepts both kinds in separate directories", true, configMount, api.FileMount{MountPath: "/run/keys", SecretRef: secretSource}),
		Entry("rejects missing sources", false, api.FileMount{MountPath: configDir}),
		Entry("rejects two sources", false, api.FileMount{MountPath: configDir, ConfigMapRef: configSource, SecretRef: secretSource}),
		Entry("rejects repeated directories", false, configMount, api.FileMount{MountPath: configDir, SecretRef: secretSource}),
		Entry("rejects an empty name", false, api.FileMount{MountPath: configDir, SecretRef: &api.FileSource{}}),
		Entry("rejects cross-namespace references", false, api.FileMount{MountPath: configDir, ConfigMapRef: &api.FileSource{Name: "other/config"}}),
		Entry("rejects relative directories", false, api.FileMount{MountPath: "relative", SecretRef: secretSource}),
		Entry("rejects shadowing the default workspace", false, api.FileMount{MountPath: "/workspace", SecretRef: secretSource}),
	)

	DescribeTable("validates runtime configuration", func(image string, port int32, valid bool) {
		ctx := context.Background()
		a := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "runtime-", Namespace: metav1.NamespaceDefault},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: image, Port: &port}},
		}
		err := k8sClient.Create(ctx, a)
		if !valid {
			Expect(errors.IsInvalid(err)).To(BeTrue(), "expected a validation error, got %v", err)
			return
		}
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		Expect(a.Spec.Runtime.Port).To(HaveValue(Equal(port)))
	},
		Entry("rejects an empty image", "", int32(8080), false),
		Entry("rejects explicit zero", "echo:v1", int32(0), false),
		Entry("accepts the first port", "echo:v1", int32(1), true),
		Entry("accepts the last port", "echo:v1", int32(65535), true),
		Entry("rejects ports above the limit", "echo:v1", int32(65536), false),
	)

	It("keeps desired state and controller observations independent", func() {
		ctx := context.Background()
		a := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "echo-", Namespace: metav1.NamespaceDefault},
			Spec: api.AgentSpec{
				Runtime: api.AgentRuntime{Image: "example.invalid/echo:v1"},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, a)).To(Succeed()) })
		Expect(a.Spec.Replicas).To(HaveValue(Equal(int32(1))))
		Expect(a.Spec.Runtime.Port).To(HaveValue(Equal(int32(8080))))
		Expect(a.Status.ReadyReplicas).To(BeNil())
		generation := a.Generation

		By("reporting zero ready Pods without changing the desired count")
		a.Status.ObservedGeneration = generation
		a.Status.ReadyReplicas = new(int32)
		a.Spec.Replicas = new(int32)
		Expect(k8sClient.Status().Update(ctx, a)).To(Succeed())
		Expect(a.Generation).To(Equal(generation))
		Expect(a.Spec.Replicas).To(HaveValue(Equal(int32(1))))
		Expect(a.Status.ReadyReplicas).To(HaveValue(BeZero()))

		By("scaling to zero without overwriting the previous observation")
		a.Spec.Replicas = new(int32)
		a.Status = api.AgentStatus{}
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Expect(a.Spec.Replicas).To(HaveValue(BeZero()))
		Expect(a.Generation).To(Equal(generation + 1))
		Expect(a.Status.ObservedGeneration).To(Equal(generation))
		Expect(a.Status.ReadyReplicas).To(HaveValue(BeZero()))

		By("rejecting negative readiness counts")
		negative := int32(-1)
		a.Status.ReadyReplicas = &negative
		Expect(errors.IsInvalid(k8sClient.Status().Update(ctx, a))).To(BeTrue())
	})
})
