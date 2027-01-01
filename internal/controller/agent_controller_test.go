package controller

import (
	"strings"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apps "k8s.io/client-go/applyconfigurations/apps/v1"
	core "k8s.io/client-go/applyconfigurations/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

func mixedMount(configPath, credentialPath string) api.FileMount {
	return api.FileMount{
		MountPath: testCredentialsDir,
		Sources: []api.FileProjection{
			{ConfigMapRef: &api.FileSource{Name: "configuration", Items: []api.FileItem{{Key: "user", Path: configPath}}}},
			{SecretRef: &api.FileSource{Name: testCredentialSecret, Items: []api.FileItem{{Key: testCredentialKey, Path: credentialPath}}}},
		},
	}
}

var _ = Describe("Agent controller", func() {
	var agent *api.Agent
	var req reconcile.Request
	var r *AgentReconciler

	const modelVariable = "MODEL"
	telemetryVariable := corev1.EnvVar{Name: "OTEL_SERVICE_NAME", Value: "echo"}
	applyTelemetry := func() {
		GinkgoHelper()
		telemetry := core.Container().WithName("agent").WithEnv(core.EnvVar().WithName(telemetryVariable.Name).WithValue(telemetryVariable.Value))
		cfg := apps.Deployment(agent.Name, agent.Namespace).WithSpec(apps.DeploymentSpec().
			WithTemplate(core.PodTemplateSpec().WithSpec(core.PodSpec().WithContainers(telemetry))))
		Expect(k8sClient.Apply(ctx, cfg, client.FieldOwner("telemetry-lab"))).To(Succeed())
	}

	BeforeEach(func() {
		agent = &api.Agent{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "echo-", Namespace: metav1.NamespaceDefault},
			Spec:       api.AgentSpec{Runtime: api.AgentRuntime{Image: "example.invalid/echo:v1"}},
		}
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		req = reconcile.Request{NamespacedName: client.ObjectKeyFromObject(agent)}
		r = &AgentReconciler{Client: k8sClient, APIReader: k8sClient, Scheme: k8sClient.Scheme()}
		DeferCleanup(func() {
			// envtest runs without the Kubernetes garbage collector.
			svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace}}
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, svc))).To(Succeed())
			d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace}}
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, d))).To(Succeed())
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, agent))).To(Succeed())
		})
	})

	It("uses a separate gateway projection only with an explicit caller identity", func() {
		agent.Spec.GatewayClient = &api.GatewayClientSpec{Enabled: true}
		for _, name := range []string{"", "default"} {
			agent.Spec.ServiceAccountName = name
			Expect(apierrors.IsInvalid(k8sClient.Update(ctx, agent))).To(BeTrue())
		}
		agent.Spec.ServiceAccountName = "planner"
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		var d appsv1.Deployment
		Expect(k8sClient.Get(ctx, req.NamespacedName, &d)).To(Succeed())
		pod := d.Spec.Template.Spec
		Expect(pod.ServiceAccountName).To(Equal("planner"))
		Expect(pod.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		Expect(pod.Containers[0].VolumeMounts).To(ContainElement(corev1.VolumeMount{Name: "gateway-client", MountPath: gatewayMountPath, ReadOnly: true}))
		Expect(pod.Volumes).To(HaveLen(2))
		projection := pod.Volumes[1].Projected
		Expect(projection).NotTo(BeNil())
		Expect(projection.Sources).To(HaveLen(2))
		Expect(projection.Sources[0].ServiceAccountToken.Audience).To(Equal(api.GatewayAudience))
		Expect(projection.Sources[1].ConfigMap.Name).To(Equal("gateway-ca"))
		Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
		agent.Spec.GatewayClient = nil
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, &d)).To(Succeed())
		Expect(d.Spec.Template.Spec.Volumes).To(HaveLen(1))
		Expect(d.Spec.Template.Spec.Containers[0].VolumeMounts).To(HaveLen(1))
	})

	It("keeps file and claim mounts from covering the gateway token or CA", func() {
		agent.Spec.GatewayClient = &api.GatewayClientSpec{Enabled: true}
		agent.Spec.Runtime.Files = []api.FileMount{{MountPath: gatewayMountPath + "/token"}}
		Expect(validateMounts(agent)).To(HaveOccurred())
		agent.Spec.Runtime.Files = nil
		agent.Spec.PersistentMounts = []api.PersistentMount{{MountPath: "/var/run"}}
		Expect(validateMounts(agent)).To(HaveOccurred())
		agent.Spec.PersistentMounts[0].MountPath = gatewayMountPath + "-other"
		Expect(validateMounts(agent)).To(Succeed())
	})

	It("blocks startup, scales down on unsupported egress and recovers when policy is restored", func() {
		key := req.NamespacedName
		policy := &networkingv1.NetworkPolicy{}
		d := &appsv1.Deployment{}
		reconcileWith := func(egress *api.EgressSpec) error {
			GinkgoHelper()
			Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
			agent.Spec.Security = &api.SecuritySpec{Egress: egress}
			Expect(k8sClient.Update(ctx, agent)).To(Succeed())
			_, err := r.Reconcile(ctx, req)
			return err
		}
		deny := &api.EgressSpec{Mode: api.EgressDenyAll}
		Expect(reconcileWith(deny)).To(MatchError(errEgressBlocked))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, d))).To(BeTrue())
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		Expect(meta.FindStatusCondition(agent.Status.Conditions, api.ConditionReady).Reason).To(Equal("EgressBlocked"))

		r.NetworkPolicyEnabled = true
		Expect(reconcileWith(deny)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, policy)).To(Succeed())
		Expect(metav1.IsControlledBy(policy, agent)).To(BeTrue())
		Expect(policy.Spec.PodSelector.MatchLabels).To(Equal(agentSelector(agent)))
		Expect(policy.Spec.PolicyTypes).To(ConsistOf(networkingv1.PolicyTypeEgress))
		Expect(policy.Spec.Egress).To(BeEmpty())
		Expect(k8sClient.Get(ctx, key, d)).To(Succeed())
		Expect(d.Spec.Replicas).To(HaveValue(Equal(int32(1))))

		allow := &api.EgressSpec{Mode: api.EgressAllowList, Allow: []api.EgressRule{
			{CIDR: "192.0.2.0/24", Port: 443}, {Domain: "example.org", Port: 8443},
		}}
		Expect(reconcileWith(allow)).To(MatchError(errEgressBlocked))
		Expect(k8sClient.Get(ctx, key, d)).To(Succeed())
		Expect(d.Spec.Replicas).To(HaveValue(BeZero()))
		Expect(k8sClient.Get(ctx, key, policy)).To(Succeed())
		Expect(policy.Spec.Egress).To(BeEmpty())

		allow.Allow[1] = api.EgressRule{CIDR: "198.51.100.0/24", Port: 8443}
		Expect(reconcileWith(allow)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, d)).To(Succeed())
		Expect(d.Spec.Replicas).To(HaveValue(Equal(int32(1))))
		Expect(k8sClient.Get(ctx, key, policy)).To(Succeed())
		Expect(policy.Spec.Egress).To(HaveLen(2))
		for i, rule := range policy.Spec.Egress {
			Expect(rule.To).To(HaveLen(1))
			Expect(rule.Ports).To(HaveLen(1))
			Expect(rule.To[0].IPBlock.CIDR).To(Equal(allow.Allow[i].CIDR))
			Expect(rule.Ports[0].Port.IntVal).To(Equal(allow.Allow[i].Port))
			Expect(rule.Ports[0].Protocol).To(HaveValue(Equal(corev1.ProtocolTCP)))
		}
		Expect(reconcileWith(nil)).To(Succeed())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, policy))).To(BeTrue())
	})

	It("requires fresh Cilium validation for each domain policy and removes obsolete permissions", func() {
		key := req.NamespacedName
		r.NetworkPolicyEnabled = true
		r.CiliumEnabled = true
		cnp := &ciliumv2.CiliumNetworkPolicy{}
		native := &networkingv1.NetworkPolicy{}
		deployment := &appsv1.Deployment{}
		DeferCleanup(func() {
			for _, obj := range []client.Object{cnp, native} {
				if k8sClient.Get(ctx, key, obj) == nil {
					Expect(k8sClient.Delete(ctx, obj)).To(Succeed())
				}
			}
		})
		run := func() error {
			GinkgoHelper()
			_, err := r.Reconcile(ctx, req)
			return err
		}
		change := func(rules ...api.EgressRule) {
			GinkgoHelper()
			Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
			agent.Spec.Security = &api.SecuritySpec{Egress: &api.EgressSpec{Mode: api.EgressAllowList, Allow: rules}}
			Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		}
		validate := func(status corev1.ConditionStatus) {
			GinkgoHelper()
			Expect(k8sClient.Get(ctx, key, cnp)).To(Succeed())
			cnp.Status.Conditions = []ciliumv2.NetworkPolicyCondition{{Type: ciliumv2.PolicyConditionValid, Status: status}}
			Expect(k8sClient.Status().Update(ctx, cnp)).To(Succeed())
		}

		domain := api.EgressRule{Domain: "tools.example.org", Port: 443}
		change(domain)
		Expect(run()).To(MatchError(errEgressBlocked))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, cnp))).To(BeTrue())
		r.ciliumAvailable = true
		Expect(run()).To(MatchError(errCiliumPending))
		Expect(k8sClient.Get(ctx, key, native)).To(Succeed())
		Expect(native.Spec.Egress).To(BeEmpty())
		Expect(k8sClient.Get(ctx, key, cnp)).To(Succeed())
		Expect(metav1.IsControlledBy(cnp, agent)).To(BeTrue())
		uid := cnp.UID
		Expect(run()).To(MatchError(errCiliumPending))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, deployment))).To(BeTrue())
		validate(corev1.ConditionTrue)
		Expect(run()).To(Succeed())
		Expect(k8sClient.Get(ctx, key, deployment)).To(Succeed())
		Expect(deployment.Spec.Replicas).To(HaveValue(Equal(int32(1))))
		version := cnp.ResourceVersion
		Expect(run()).To(Succeed())
		Expect(k8sClient.Get(ctx, key, cnp)).To(Succeed())
		Expect(cnp.ResourceVersion).To(Equal(version))

		validate(corev1.ConditionFalse)
		Expect(run()).To(MatchError(errEgressBlocked))
		Expect(k8sClient.Get(ctx, key, deployment)).To(Succeed())
		Expect(deployment.Spec.Replicas).To(HaveValue(BeZero()))
		validate(corev1.ConditionTrue)
		Expect(run()).To(Succeed())

		cidr := api.EgressRule{CIDR: "203.0.113.0/24", Port: 8443}
		domain.Port = 9443
		change(domain, cidr)
		Expect(run()).To(MatchError(errCiliumPending))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, cnp))).To(BeTrue())
		Expect(run()).To(MatchError(errCiliumPending))
		Expect(k8sClient.Get(ctx, key, cnp)).To(Succeed())
		Expect(cnp.UID).NotTo(Equal(uid))
		Expect(cnp.Status.Conditions).To(BeEmpty())
		Expect(cnp.Spec.Egress[0].ToPorts[0].Ports[0].Port).To(Equal("9443"))
		Expect(k8sClient.Get(ctx, key, native)).To(Succeed())
		Expect(native.Spec.Egress).To(HaveLen(1))
		Expect(native.Spec.Egress[0].To[0].IPBlock.CIDR).To(Equal(cidr.CIDR))
		validate(corev1.ConditionTrue)
		Expect(run()).To(Succeed())

		r.CiliumEnabled = false
		change(cidr)
		Expect(run()).To(MatchError(errCiliumPending))
		Expect(run()).To(Succeed())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, cnp))).To(BeTrue())
	})

	It("never adopts or deletes a foreign Cilium policy", func() {
		r.CiliumEnabled = true
		r.ciliumAvailable = true
		r.NetworkPolicyEnabled = true
		agent.Spec.Security = &api.SecuritySpec{Egress: &api.EgressSpec{
			Mode: api.EgressAllowList, Allow: []api.EgressRule{{Domain: "foreign.example.org", Port: 443}},
		}}
		foreign := serviceTarget(agent).ciliumPolicy()
		Expect(k8sClient.Create(ctx, foreign)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, foreign)).To(Succeed()) })
		version := foreign.ResourceVersion
		Expect(r.reconcileCiliumPolicy(ctx, agent, serviceTarget(agent).ciliumPolicy())).To(HaveOccurred())
		Expect(r.reconcileCiliumPolicy(ctx, agent, nil)).To(Succeed())
		Expect(k8sClient.Get(ctx, req.NamespacedName, foreign)).To(Succeed())
		Expect(foreign.ResourceVersion).To(Equal(version))
	})

	It("leaves a foreign policy untouched and blocks the restricted Deployment", func() {
		key := req.NamespacedName
		policy := &networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       networkingv1.NetworkPolicySpec{PodSelector: metav1.LabelSelector{}},
		}
		Expect(k8sClient.Create(ctx, policy)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, policy)).To(Succeed()) })
		version := policy.ResourceVersion
		r.NetworkPolicyEnabled = true
		agent.Spec.Security = &api.SecuritySpec{Egress: &api.EgressSpec{Mode: api.EgressDenyAll}}
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		_, err := r.Reconcile(ctx, req)
		Expect(err).To(MatchError(errEgressBlocked))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &appsv1.Deployment{}))).To(BeTrue())
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		agent.Spec.Security = nil
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, policy)).To(Succeed())
		Expect(policy.ResourceVersion).To(Equal(version))
	})

	It("keeps the security baseline while applying and clearing container overrides", func() {
		override := &api.SecuritySpec{RunAsUser: new(int64(1000)), ReadOnlyRootFilesystem: new(false)}
		for _, setting := range []*api.SecuritySpec{nil, override, nil} {
			agent.Spec.Security = setting
			d, err := r.reconcileDeployment(ctx, agent)
			Expect(err).NotTo(HaveOccurred())
			pod := d.Spec.Template.Spec
			Expect(pod.SecurityContext.RunAsNonRoot).To(HaveValue(BeTrue()))
			Expect(pod.SecurityContext.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))

			security := pod.Containers[0].SecurityContext
			Expect(security.AllowPrivilegeEscalation).To(HaveValue(BeFalse()))
			Expect(security.Capabilities.Drop).To(ConsistOf(corev1.Capability("ALL")))
			if setting == nil {
				Expect(security.RunAsUser).To(BeNil())
				Expect(security.ReadOnlyRootFilesystem).To(HaveValue(BeTrue()))
			} else {
				Expect(security.RunAsUser).To(HaveValue(Equal(int64(1000))))
				Expect(security.ReadOnlyRootFilesystem).To(HaveValue(BeFalse()))
			}

			again, err := r.reconcileDeployment(ctx, agent)
			Expect(err).NotTo(HaveOccurred())
			Expect(again.ResourceVersion).To(Equal(d.ResourceVersion))
		}
	})

	It("selects and clears workload identities without enabling automatic API credentials", func() {
		const defaultAccount = "default"
		for _, identity := range []struct{ requested, expected string }{
			{"", defaultAccount},
			{"research-reader", "research-reader"},
			{"research-writer", "research-writer"},
			{"", defaultAccount},
		} {
			agent.Spec.ServiceAccountName = identity.requested
			Expect(k8sClient.Update(ctx, agent)).To(Succeed())
			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
			d := &appsv1.Deployment{}
			Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
			pod := d.Spec.Template.Spec
			Expect(pod.ServiceAccountName).To(Equal(identity.expected))
			Expect(pod.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		}
	})

	It("mounts API credentials only while opted in", func() {
		agent.Spec.ServiceAccountName = "diagnostics-agent"
		for _, setting := range []*bool{new(true), new(false), new(true), nil} {
			agent.Spec.AutomountServiceAccountToken = setting
			Expect(k8sClient.Update(ctx, agent)).To(Succeed())
			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
			d := &appsv1.Deployment{}
			Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
			pod := d.Spec.Template.Spec
			Expect(pod.ServiceAccountName).To(Equal(agent.Spec.ServiceAccountName))
			Expect(pod.AutomountServiceAccountToken).To(HaveValue(Equal(setting != nil && *setting)))
		}
	})

	It("validates selected files per mount, including byte limits and directory conflicts", func() {
		file := mixedMount("auth/user", "auth/key")
		other := file
		other.MountPath = "/etc/other"
		agent.Spec.Runtime.Files = []api.FileMount{file, other}
		Expect(validateMounts(agent)).To(Succeed())
		Expect(validateFileItems(mixedMount("auth", "auth/key"))).To(MatchError(ContainSubstring("both a file and a directory")))
		Expect(validateFileItems(mixedMount("auth/key", "auth"))).To(HaveOccurred())
		Expect(validateFileItems(mixedMount("auth", "auth-2/key"))).To(Succeed())
		Expect(validateFileItems(mixedMount("a", strings.Repeat("a", 255)))).To(Succeed())
		Expect(validateFileItems(mixedMount("a", strings.Repeat("é", 128)))).To(MatchError(ContainSubstring("255 bytes")))
		long := strings.Repeat(strings.Repeat("é", 127)+"/", 17) + "key"
		Expect(validateFileItems(mixedMount("a", long))).To(MatchError(ContainSubstring("4096 bytes")))
		ref := file.Sources[1].SecretRef
		ref.Items = append(ref.Items, ref.Items[0])
		Expect(validateFileItems(api.FileMount{SecretRef: ref})).To(MatchError(ContainSubstring("duplicate output path")))
		ref.Items = []api.FileItem{}
		Expect(validateFileItems(api.FileMount{SecretRef: ref})).To(HaveOccurred())
	})

	It("stops a broader Service projection on invalid selection and recovers after correction", func() {
		reconcileFiles := func(file api.FileMount) error {
			GinkgoHelper()
			Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
			agent.Spec.Runtime.Files = []api.FileMount{file}
			Expect(k8sClient.Update(ctx, agent)).To(Succeed())
			_, err := r.Reconcile(ctx, req)
			return err
		}
		d := &appsv1.Deployment{}
		Expect(reconcileFiles(api.FileMount{MountPath: testCredentialsDir, SecretRef: &api.FileSource{Name: testCredentialSecret}})).To(Succeed())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.Spec.Replicas).To(HaveValue(Equal(int32(1))))
		Expect(reconcileFiles(mixedMount(testTokenFile, testTokenFile))).To(MatchError(ContainSubstring("duplicate output path")))
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.Spec.Replicas).To(HaveValue(BeZero()))
		Expect(reconcileFiles(mixedMount("username", testTokenFile))).To(Succeed())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.Spec.Replicas).To(HaveValue(Equal(int32(1))))
		Expect(d.Spec.Template.Spec.Volumes[1].Projected.Sources[1].Secret.Items).To(HaveLen(1))
	})

	It("blocks OnDemand registration for duplicate output paths across sources", func() {
		agent.Spec.Execution.Mode = api.ExecutionOnDemand
		agent.Spec.Runtime.Files = []api.FileMount{mixedMount(testTokenFile, testTokenFile)}
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		_, err := r.Reconcile(ctx, req)
		Expect(err).To(MatchError(ContainSubstring("duplicate output path")))
		Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
		Expect(meta.IsStatusConditionFalse(agent.Status.Conditions, api.ConditionReady)).To(BeTrue())
		Expect(meta.FindStatusCondition(agent.Status.Conditions, api.ConditionReady).Reason).To(Equal("RegistrationBlocked"))
	})

	It("replaces selected keys without retaining a removed credential", func() {
		const tokenPath = "github/token"
		config := &api.FileSource{Name: "settings", Items: []api.FileItem{{Key: "base", Path: "app.yaml"}}}
		secret := &api.FileSource{Name: testCredentialSecret, Items: []api.FileItem{
			{Key: testTokenFile, Path: tokenPath},
			{Key: "signature", Path: "github/signature"},
		}}
		agent.Spec.Runtime.Files = []api.FileMount{{
			MountPath: testCredentialsDir,
			Sources:   []api.FileProjection{{ConfigMapRef: config}, {SecretRef: secret}},
		}}
		projections := func() []corev1.VolumeProjection {
			GinkgoHelper()
			d, err := r.reconcileDeployment(ctx, agent)
			Expect(err).NotTo(HaveOccurred())
			pod := d.Spec.Template.Spec
			Expect(pod.Containers[0].VolumeMounts).To(ContainElement(corev1.VolumeMount{
				Name: pod.Volumes[1].Name, MountPath: testCredentialsDir, ReadOnly: true,
			}))
			return pod.Volumes[1].Projected.Sources
		}
		initial := projections()
		Expect(initial[0].ConfigMap.Items).To(Equal([]corev1.KeyToPath{{Key: "base", Path: "app.yaml"}}))
		Expect(initial[1].Secret.Items).To(Equal([]corev1.KeyToPath{
			{Key: testTokenFile, Path: tokenPath}, {Key: "signature", Path: "github/signature"},
		}))
		secret.Items = secret.Items[:1]
		Expect(projections()[1].Secret.Items).To(Equal([]corev1.KeyToPath{{Key: testTokenFile, Path: tokenPath}}))
		secret.Items = nil
		Expect(projections()[1].Secret.Items).To(BeEmpty())
	})

	It("projects files read-only in order and prunes removed mounts", func() {
		config := &api.FileSource{Name: "defaults"}
		secret := &api.FileSource{Name: "overrides"}
		dir := "/etc/demo"
		agent.Spec.Runtime.Files = []api.FileMount{{MountPath: dir, ConfigMapRef: config}}
		d, err := r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		pod := d.Spec.Template.Spec
		Expect(pod.Volumes).To(HaveLen(2))
		name := pod.Volumes[1].Name
		Expect(pod.Containers[0].VolumeMounts).To(ContainElement(corev1.VolumeMount{Name: name, MountPath: dir, ReadOnly: true}))
		Expect(pod.Volumes[1].Projected.Sources).To(HaveLen(1))
		Expect(pod.Volumes[1].Projected.Sources[0].ConfigMap.Name).To(Equal(config.Name))

		agent.Spec.Runtime.Files[0] = api.FileMount{MountPath: dir, Sources: []api.FileProjection{{ConfigMapRef: config}, {SecretRef: secret}}}
		d, err = r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		v := d.Spec.Template.Spec.Volumes[1]
		Expect(v.Name).To(Equal(name))
		Expect(v.Projected.Sources).To(HaveLen(2))
		Expect(v.Projected.Sources[0].ConfigMap.Name).To(Equal(config.Name))
		Expect(v.Projected.Sources[1].Secret.Name).To(Equal(secret.Name))
		agent.Spec.Runtime.Files[0].Sources = []api.FileProjection{{SecretRef: secret}, {ConfigMapRef: config}}
		d, err = r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(d.Spec.Template.Spec.Volumes[1].Projected.Sources[0].Secret.Name).To(Equal(secret.Name))
		again, err := r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(again.ResourceVersion).To(Equal(d.ResourceVersion))

		agent.Spec.PersistentMounts = []api.PersistentMount{{ClaimName: "conflicting", MountPath: dir}}
		_, err = r.reconcileServiceWorkload(ctx, agent)
		Expect(err).To(MatchError(ContainSubstring("both runtime.files and persistentMounts")))
		Expect(k8sClient.Get(ctx, req.NamespacedName, again)).To(Succeed())
		Expect(*again.Spec.Replicas).To(BeZero())
		Expect(again.Spec.Template).To(Equal(d.Spec.Template))
		agent.Spec.PersistentMounts = nil
		agent.Spec.Runtime.Files = nil
		d, err = r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(d.Spec.Template.Spec.Volumes).To(HaveLen(1))
		Expect(d.Spec.Template.Spec.Containers[0].VolumeMounts).To(HaveLen(1))
	})

	It("reconciles independent scratch and persistent mounts without claiming external storage", func() {
		reconcileStorage := func() *appsv1.Deployment {
			GinkgoHelper()
			Expect(k8sClient.Update(ctx, agent)).To(Succeed())
			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
			d := &appsv1.Deployment{}
			Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
			return d
		}
		data := api.PersistentMount{ClaimName: "research-data", MountPath: "/var/lib/agent"}
		cache := api.PersistentMount{ClaimName: "dependencies", MountPath: "/root/.cache", ReadOnly: true}
		agent.Spec.PersistentMounts = []api.PersistentMount{data, cache}
		d := reconcileStorage()
		pod := &d.Spec.Template.Spec
		Expect(pod.Volumes).To(HaveLen(3))
		Expect(pod.Volumes[0].EmptyDir.SizeLimit.String()).To(Equal("1Gi"))
		Expect(pod.Containers[0].VolumeMounts[0].MountPath).To(Equal(workspaceMountPath))
		for i, m := range agent.Spec.PersistentMounts {
			v := pod.Volumes[i+1]
			Expect(v.PersistentVolumeClaim).To(Equal(&corev1.PersistentVolumeClaimVolumeSource{ClaimName: m.ClaimName, ReadOnly: m.ReadOnly}))
			Expect(pod.Containers[0].VolumeMounts[i+1]).To(Equal(corev1.VolumeMount{Name: v.Name, MountPath: m.MountPath, ReadOnly: m.ReadOnly}))
			key := client.ObjectKey{Namespace: agent.Namespace, Name: m.ClaimName}
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &corev1.PersistentVolumeClaim{}))).To(BeTrue())
		}
		dataVolume, cacheVolume := pod.Volumes[1], pod.Volumes[2]
		again, err := r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(again.ResourceVersion).To(Equal(d.ResourceVersion))

		extra := corev1.Volume{Name: "external", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
		extraMount := corev1.VolumeMount{Name: extra.Name, MountPath: "/external"}
		pod.Volumes = append(pod.Volumes, extra)
		pod.Containers[0].VolumeMounts = append(pod.Containers[0].VolumeMounts, extraMount)
		Expect(k8sClient.Update(ctx, d, client.FieldOwner("other-controller"))).To(Succeed())

		agent.Spec.Workspace = &api.AgentWorkspace{SizeLimit: new(resource.MustParse("5Gi"))}
		agent.Spec.PersistentMounts = []api.PersistentMount{cache, data}
		d = reconcileStorage()
		scratch := corev1.Volume{Name: workspaceVolumeName, VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: agent.Spec.Workspace.SizeLimit}}}
		Expect(d.Spec.Template.Spec.Volumes).To(ConsistOf(scratch, cacheVolume, dataVolume, extra))

		agent.Spec.Workspace.Enabled = new(false)
		agent.Spec.PersistentMounts = []api.PersistentMount{cache}
		d = reconcileStorage()
		Expect(d.Spec.Template.Spec.Volumes).To(ConsistOf(cacheVolume, extra))
		Expect(d.Spec.Template.Spec.Containers[0].VolumeMounts).To(ConsistOf(extraMount,
			corev1.VolumeMount{Name: cacheVolume.Name, MountPath: cache.MountPath, ReadOnly: true}))
		agent.Spec.PersistentMounts = nil
		d = reconcileStorage()
		Expect(d.Spec.Template.Spec.Volumes).To(ConsistOf(extra))
		Expect(d.Spec.Template.Spec.Containers[0].VolumeMounts).To(ConsistOf(extraMount))
	})

	It("applies, updates and clears per-replica resources", func() {
		d := &appsv1.Deployment{}
		reconcile := func() corev1.ResourceRequirements {
			GinkgoHelper()
			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
			Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
			return d.Spec.Template.Spec.Containers[0].Resources
		}
		agent.Spec.Runtime.Resources = &api.AgentResources{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")},
		}
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		got := reconcile()
		Expect(got.Requests.Cpu().MilliValue()).To(Equal(int64(250)))
		Expect(got.Limits.Memory().Value()).To(Equal(int64(512 << 20)))
		version := d.ResourceVersion
		reconcile()
		Expect(d.ResourceVersion).To(Equal(version))

		agent.Spec.Runtime.Resources.Requests[corev1.ResourceCPU] = resource.MustParse("500m")
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		got = reconcile()
		Expect(got.Requests.Cpu().MilliValue()).To(Equal(int64(500)))

		agent.Spec.Runtime.Resources = nil
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		got = reconcile()
		Expect(got.Requests).To(BeEmpty())
		Expect(got.Limits).To(BeEmpty())
	})

	It("reports availability throughout a rollout and readiness only after convergence", func() {
		agent.Spec.Replicas = new(int32(2))
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		reconcileAndRead := func() {
			GinkgoHelper()
			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
			Expect(agent.Status.ObservedGeneration).To(Equal(agent.Generation))
			for _, c := range agent.Status.Conditions {
				Expect(c.ObservedGeneration).To(Equal(agent.Generation))
			}
		}
		reconcileAndRead()
		d := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		By("replaying a surge with one updated Pod and two available replicas")
		d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Replicas: 3,
			ReadyReplicas: 3, AvailableReplicas: 2, UpdatedReplicas: 1}
		Expect(k8sClient.Status().Update(ctx, d)).To(Succeed())
		reconcileAndRead()
		Expect(agent.Status.ReadyReplicas).To(HaveValue(Equal(int32(3))))
		Expect(meta.IsStatusConditionTrue(agent.Status.Conditions, api.ConditionAvailable)).To(BeTrue())
		Expect(meta.IsStatusConditionFalse(agent.Status.Conditions, api.ConditionReady)).To(BeTrue())
		availableSince := meta.FindStatusCondition(agent.Status.Conditions, api.ConditionAvailable).LastTransitionTime

		By("waiting for the Deployment controller to observe its latest generation")
		d.Status.Replicas, d.Status.ReadyReplicas, d.Status.UpdatedReplicas = 2, 2, 2
		d.Status.ObservedGeneration = 0
		Expect(k8sClient.Status().Update(ctx, d)).To(Succeed())
		reconcileAndRead()
		Expect(meta.IsStatusConditionFalse(agent.Status.Conditions, api.ConditionReady)).To(BeTrue())

		d.Status.ObservedGeneration = d.Generation
		Expect(k8sClient.Status().Update(ctx, d)).To(Succeed())
		reconcileAndRead()
		Expect(meta.IsStatusConditionTrue(agent.Status.Conditions, api.ConditionReady)).To(BeTrue())
		Expect(meta.FindStatusCondition(agent.Status.Conditions, api.ConditionAvailable).LastTransitionTime).To(Equal(availableSince))
		version := agent.ResourceVersion
		reconcileAndRead()
		Expect(agent.ResourceVersion).To(Equal(version))

		By("reporting a completed scale to zero as ready but unavailable")
		agent.Spec.Replicas = new(int32(0))
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		reconcileAndRead()
		Expect(meta.IsStatusConditionFalse(agent.Status.Conditions, api.ConditionReady)).To(BeTrue())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation}
		Expect(k8sClient.Status().Update(ctx, d)).To(Succeed())
		reconcileAndRead()
		Expect(meta.IsStatusConditionTrue(agent.Status.Conditions, api.ConditionReady)).To(BeTrue())
		Expect(meta.FindStatusCondition(agent.Status.Conditions, api.ConditionReady).Reason).To(Equal("ScaledToZero"))
		Expect(meta.IsStatusConditionFalse(agent.Status.Conditions, api.ConditionAvailable)).To(BeTrue())
	})

	It("maintains one stable HTTP Service matching the Deployment's Pods", func() {
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		svc := &corev1.Service{}
		Expect(k8sClient.Get(ctx, req.NamespacedName, svc)).To(Succeed())
		Expect(metav1.IsControlledBy(svc, agent)).To(BeTrue())
		Expect(svc.Spec.Type).To(Equal(corev1.ServiceTypeClusterIP))
		Expect(svc.Spec.ClusterIP).NotTo(BeEmpty())
		d := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(svc.Spec.Selector).To(Equal(d.Spec.Template.Labels))
		Expect(svc.Spec.Ports).To(HaveLen(1))
		Expect(svc.Spec.Ports[0].Port).To(Equal(int32(80)))
		Expect(svc.Spec.Ports[0].TargetPort.StrVal).To(Equal(d.Spec.Template.Spec.Containers[0].Ports[0].Name))
		original := svc.DeepCopy()

		By("leaving the Service unchanged across a runtime port change")
		Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
		agent.Spec.Runtime.Port = new(int32(9090))
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, svc)).To(Succeed())
		Expect(svc.ResourceVersion).To(Equal(original.ResourceVersion))

		By("repairing routing without replacing the virtual IP or dropping annotations")
		svc.Spec.Selector = map[string]string{"wrong": "selector"}
		svc.Spec.Ports[0].Port = 1234
		svc.Annotations = map[string]string{"note": "keep"}
		Expect(k8sClient.Update(ctx, svc)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, svc)).To(Succeed())
		Expect(svc.Spec).To(Equal(original.Spec))
		Expect(svc.Annotations).To(HaveKeyWithValue("note", "keep"))

		By("recreating a deleted Service")
		Expect(k8sClient.Delete(ctx, svc)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, svc)).To(Succeed())
		Expect(svc.UID).NotTo(Equal(original.UID))
		Expect(metav1.IsControlledBy(svc, agent)).To(BeTrue())
	})

	It("refuses to take over an unrelated Service", func() {
		svc := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace},
			Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 1234}}},
		}
		Expect(k8sClient.Create(ctx, svc)).To(Succeed())
		version := svc.ResourceVersion
		_, err := r.Reconcile(ctx, req)
		Expect(err).To(MatchError(ContainSubstring("not controlled by Agent")))
		Expect(k8sClient.Get(ctx, req.NamespacedName, svc)).To(Succeed())
		Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
		Expect(meta.IsStatusConditionFalse(agent.Status.Conditions, api.ConditionReady)).To(BeTrue())
		Expect(meta.FindStatusCondition(agent.Status.Conditions, api.ConditionServiceReady).Reason).To(Equal("ServiceReconcileFailed"))
		Expect(svc.ResourceVersion).To(Equal(version))
	})

	It("refuses to overwrite a concurrent creator or transfer its fields", func() {
		other := agent.DeepCopy()
		other.UID = "other-agent"
		d, err := r.createDeployment(ctx, deploymentForAgent(other))
		Expect(err).NotTo(HaveOccurred())
		version := d.ResourceVersion
		_, err = r.createDeployment(ctx, deploymentForAgent(agent))
		Expect(apierrors.IsAlreadyExists(err)).To(BeTrue())
		_, err = r.reconcileDeployment(ctx, agent)
		Expect(err).To(MatchError(ContainSubstring("not controlled")))
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.ResourceVersion).To(Equal(version))
		Expect(metav1.IsControlledBy(d, other)).To(BeTrue())
	})

	It("resumes an interrupted creation and preserves another manager's environment", func() {
		agent.Spec.Runtime.Env = []corev1.EnvVar{{Name: modelVariable, Value: "small"}}
		d, err := r.createDeployment(ctx, deploymentForAgent(agent))
		Expect(err).NotTo(HaveOccurred())
		Expect(metav1.IsControlledBy(d, agent)).To(BeTrue())
		Expect(d.Spec.Template.Spec.Containers[0].Env).To(Equal(agent.Spec.Runtime.Env))

		applyTelemetry()
		Expect(apierrors.IsConflict(r.finishDeploymentCreation(ctx, d))).To(BeTrue())

		By("retrying with only the state persisted on the API server")
		agent.Spec.Runtime.Env = nil
		fresh, err := r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		again, err := r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(again.ResourceVersion).To(Equal(fresh.ResourceVersion))
		Expect(fresh.Spec.Template.Spec.Containers[0].Env).To(ConsistOf(telemetryVariable))
	})

	It("creates an owned Deployment once and replaces it after deletion", func() {
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		d := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.OwnerReferences).To(ConsistOf(*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))))
		Expect(metav1.IsControlledBy(d, agent)).To(BeTrue())
		Expect(d.Spec.Template.Spec.Containers[0].Image).To(Equal(agent.Spec.Runtime.Image))
		Expect(d.Spec.Replicas).To(Equal(agent.Spec.Replicas))
		version, uid := d.ResourceVersion, d.UID

		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.ResourceVersion).To(Equal(version))

		Expect(k8sClient.Delete(ctx, d, client.PropagationPolicy(metav1.DeletePropagationBackground))).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.UID).NotTo(Equal(uid))
		Expect(metav1.IsControlledBy(d, agent)).To(BeTrue())
	})

	It("reconciles both environment lists and clears removed settings", func() {
		reconcile := func() *appsv1.Deployment {
			GinkgoHelper()
			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
			d := &appsv1.Deployment{}
			Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
			return d
		}
		d := reconcile()
		external := corev1.EnvVar{Name: "FOO", Value: "bar"}
		d.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{external}
		Expect(k8sClient.Update(ctx, d)).To(Succeed())

		agent.Spec.Runtime.Env = []corev1.EnvVar{{Name: "MODE", Value: "test"}}
		agent.Spec.Runtime.EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: "settings"},
		}}}
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		d = reconcile()
		c := d.Spec.Template.Spec.Containers[0]
		Expect(c.Env).To(ConsistOf(agent.Spec.Runtime.Env[0], external))
		Expect(c.EnvFrom).To(Equal(agent.Spec.Runtime.EnvFrom))
		Expect(reconcile().ResourceVersion).To(Equal(d.ResourceVersion))

		agent.Spec.Runtime.Env = nil
		agent.Spec.Runtime.EnvFrom = nil
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		c = reconcile().Spec.Template.Spec.Containers[0]
		Expect(c.Env).To(ConsistOf(external))
		Expect(c.EnvFrom).To(BeEmpty())
	})

	It("rejects duplicate names and retains environment expansion order", func() {
		agent.Spec.Runtime.Env = []corev1.EnvVar{{Name: "Z", Value: "first"}, {Name: "Z", Value: "$(Z)"}}
		Expect(apierrors.IsInvalid(k8sClient.Update(ctx, agent))).To(BeTrue())
		agent.Spec.Runtime.Env[1].Name = "A"
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		d, err := r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(d.Spec.Template.Spec.Containers[0].Env).To(Equal(agent.Spec.Runtime.Env))
		d, err = r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(d.Spec.Template.Spec.Containers[0].Env).To(Equal(agent.Spec.Runtime.Env))
		agent.Spec.Runtime.Env = nil
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		d, err = r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(d.Spec.Template.Spec.Containers[0].Env).To(BeEmpty())
	})

	It("repairs missing defaults and preserves an application readiness handler", func() {
		d, err := r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		pod := &d.Spec.Template.Spec
		pod.AutomountServiceAccountToken = nil
		pod.Containers[0].Ports = nil
		pod.Containers[0].ReadinessProbe = nil
		Expect(k8sClient.Update(ctx, d)).To(Succeed())
		d, err = r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		pod = &d.Spec.Template.Spec
		Expect(pod.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		Expect(pod.Containers[0].Ports).To(HaveLen(1))
		Expect(pod.Containers[0].ReadinessProbe.TCPSocket.Port.StrVal).To(Equal(httpPortName))
		pod.Containers[0].ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
			Path: "/health", Port: pod.Containers[0].ReadinessProbe.TCPSocket.Port}}}
		Expect(k8sClient.Update(ctx, d)).To(Succeed())
		d, err = r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(d.Spec.Template.Spec.Containers[0].ReadinessProbe.HTTPGet.Path).To(Equal("/health"))
	})

	It("reclaims a conflicting variable and updates the image in the same apply", func() {
		d, err := r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		c := core.Container().WithName("agent").WithEnv(core.EnvVar().WithName(modelVariable).WithValue("small"))
		cfg := apps.Deployment(agent.Name, agent.Namespace).WithSpec(apps.DeploymentSpec().
			WithTemplate(core.PodTemplateSpec().WithSpec(core.PodSpec().WithContainers(c))))
		Expect(k8sClient.Apply(ctx, cfg, client.FieldOwner("telemetry-lab"))).To(Succeed())
		agent.Spec.Runtime.Image = "echo:v2"
		agent.Spec.Runtime.Env = []corev1.EnvVar{{Name: modelVariable, Value: "large"}}
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.Spec.Template.Spec.Containers[0].Image).To(Equal(agent.Spec.Runtime.Image))
		Expect(d.Spec.Template.Spec.Containers[0].Env).To(Equal(agent.Spec.Runtime.Env))
	})

	It("follows Agent scaling and repairs replica drift without replacing the Pod template", func() {
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		d := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		uid := d.UID

		By("scaling the Agent to zero")
		Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
		agent.Spec.Replicas = new(int32(0))
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.Spec.Replicas).To(HaveValue(BeZero()))

		By("changing the Deployment directly and adding an unrelated Pod annotation")
		d.Spec.Replicas = new(int32(3))
		d.Spec.Template.Annotations = map[string]string{"example.com/owner": "platform"}
		Expect(k8sClient.Update(ctx, d)).To(Succeed())
		template := d.Spec.Template.DeepCopy()
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.UID).To(Equal(uid))
		Expect(d.Spec.Replicas).To(HaveValue(BeZero()))
		Expect(d.Spec.Template).To(Equal(*template))

		By("leaving the corrected Deployment unchanged on the next pass")
		version := d.ResourceVersion
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.ResourceVersion).To(Equal(version))
	})

	It("updates all managed fields together and preserves sidecars and additional ports", func() {
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		d := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		sidecar := corev1.Container{Name: "proxy", Image: "proxy:v1"}
		metrics := corev1.ContainerPort{Name: "metrics", ContainerPort: 9000}
		pod := &d.Spec.Template.Spec
		pod.Containers[0].Ports = append([]corev1.ContainerPort{metrics}, pod.Containers[0].Ports...)
		pod.Containers = append([]corev1.Container{sidecar}, pod.Containers...)
		Expect(k8sClient.Update(ctx, d)).To(Succeed())
		before := d.DeepCopy()

		Expect(k8sClient.Get(ctx, req.NamespacedName, agent)).To(Succeed())
		agent.Spec.Replicas = new(int32(2))
		agent.Spec.Runtime.Image = "echo:v2"
		agent.Spec.Runtime.Port = new(int32(9090))
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.Generation).To(Equal(before.Generation + 1))
		Expect(d.Spec.Replicas).To(Equal(agent.Spec.Replicas))
		containers := d.Spec.Template.Spec.Containers
		Expect(containers).To(HaveLen(2))
		Expect(containers[0]).To(Equal(before.Spec.Template.Spec.Containers[0]))
		Expect(containers[1].Image).To(Equal(agent.Spec.Runtime.Image))
		Expect(containers[1].Ports[0]).To(Equal(before.Spec.Template.Spec.Containers[1].Ports[0]))
		Expect(containers[1].Ports[1].ContainerPort).To(Equal(*agent.Spec.Runtime.Port))

		version := d.ResourceVersion
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.ResourceVersion).To(Equal(version))
	})

	It("leaves an unowned Deployment untouched even with matching labels", func() {
		desired := deploymentForAgent(agent)
		desired.OwnerReferences = nil
		d, err := r.createDeployment(ctx, desired)
		Expect(err).NotTo(HaveOccurred())
		version := d.ResourceVersion
		_, err = r.reconcileDeployment(ctx, agent)
		Expect(err).To(MatchError(ContainSubstring("not controlled by Agent")))
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.OwnerReferences).To(BeEmpty())
		Expect(d.ResourceVersion).To(Equal(version))
	})

	It("skips the handoff and apply while a Deployment is terminating", func() {
		desired := deploymentForAgent(agent).WithFinalizers("test.kohort.dev/hold")
		d, err := r.createDeployment(ctx, desired)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
			d.Finalizers = nil
			Expect(k8sClient.Update(ctx, d)).To(Succeed())
		})
		Expect(k8sClient.Delete(ctx, d, client.PropagationPolicy(metav1.DeletePropagationBackground))).To(Succeed())
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.DeletionTimestamp).NotTo(BeNil())
		agent.Spec.Replicas = new(int32(5))
		observed, err := r.reconcileDeployment(ctx, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(observed.ResourceVersion).To(Equal(d.ResourceVersion))
		Expect(observed.Spec.Replicas).To(Equal(d.Spec.Replicas))
	})

	It("leaves a previous Agent's Deployment untouched", func() {
		previous := agent.DeepCopy()
		previous.UID = "previous-uid"
		previous.Spec.Replicas = new(int32(4))
		d, createErr := r.createDeployment(ctx, deploymentForAgent(previous))
		Expect(createErr).NotTo(HaveOccurred())
		version := d.ResourceVersion
		_, err := r.Reconcile(ctx, req)
		Expect(err).To(MatchError(ContainSubstring("not controlled by Agent")))
		Expect(k8sClient.Get(ctx, req.NamespacedName, d)).To(Succeed())
		Expect(d.ResourceVersion).To(Equal(version))
	})
})
