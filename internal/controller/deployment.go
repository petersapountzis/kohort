package controller

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/sets"
	appsapply "k8s.io/client-go/applyconfigurations/apps/v1"
	coreapply "k8s.io/client-go/applyconfigurations/core/v1"
	metaapply "k8s.io/client-go/applyconfigurations/meta/v1"
	"k8s.io/client-go/util/csaupgrade"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/petersapountzis/kohort/api/v1alpha1"
)

const (
	httpPortName        = "http"
	workspaceVolumeName = "workspace"
	workspaceMountPath  = "/workspace"
	gatewayMountPath    = "/var/run/kohort"
	creationManager     = "kohort-create"
	workloadManager     = "kohort-controller"
)

func agentSelector(agent *agentsv1alpha1.Agent) map[string]string {
	return map[string]string{"agents.kohort.dev/name": agent.Name}
}

func deploymentForAgent(
	agent *agentsv1alpha1.Agent,
) *appsapply.DeploymentApplyConfiguration {
	labels := agentSelector(agent)

	owner := metaapply.OwnerReference().
		WithAPIVersion(agentsv1alpha1.SchemeGroupVersion.String()).
		WithKind("Agent").
		WithName(agent.Name).
		WithUID(agent.UID).
		WithController(true).
		WithBlockOwnerDeletion(true)

	selector := metaapply.LabelSelector().
		WithMatchLabels(labels)

	podSpec := workloadPodSpec(agent, agentContainer(agent.Spec.Runtime))

	template := coreapply.PodTemplateSpec().
		WithLabels(labels).
		WithSpec(podSpec)

	deploymentSpec := appsapply.DeploymentSpec().
		WithReplicas(ptr.Deref(agent.Spec.Replicas, 1)).
		WithSelector(selector).
		WithTemplate(template)

	return appsapply.Deployment(agent.Name, agent.Namespace).
		WithLabels(labels).
		WithOwnerReferences(owner).
		WithSpec(deploymentSpec)
}

func agentSecurityContext(spec *agentsv1alpha1.SecuritySpec) *coreapply.SecurityContextApplyConfiguration {
	if spec == nil {
		spec = &agentsv1alpha1.SecuritySpec{}
	}

	capabilities := coreapply.Capabilities().WithDrop("ALL")
	security := coreapply.SecurityContext().
		WithCapabilities(capabilities).
		WithAllowPrivilegeEscalation(false).
		WithReadOnlyRootFilesystem(ptr.Deref(spec.ReadOnlyRootFilesystem, true))
	if spec.RunAsUser != nil {
		security.WithRunAsUser(*spec.RunAsUser)
	}
	return security
}

// renderPodSpec uses the same apply configuration as Deployments for resources
// that embed a concrete PodSpec instead of an apply configuration.
func renderPodSpec(
	agent *agentsv1alpha1.Agent, container *coreapply.ContainerApplyConfiguration, restart corev1.RestartPolicy,
) (corev1.PodSpec, error) {
	var spec corev1.PodSpec
	data, err := json.Marshal(workloadPodSpec(agent, container).WithRestartPolicy(restart))
	if err != nil {
		return spec, err
	}
	err = json.Unmarshal(data, &spec)
	return spec, err
}

// workloadPodSpec shares security, identity and storage across workload types.
func workloadPodSpec(agent *agentsv1alpha1.Agent, container *coreapply.ContainerApplyConfiguration) *coreapply.PodSpecApplyConfiguration {
	container.WithSecurityContext(agentSecurityContext(agent.Spec.Security))

	seccomp := coreapply.SeccompProfile().WithType(corev1.SeccompProfileTypeRuntimeDefault)
	podSecurity := coreapply.PodSecurityContext().
		WithRunAsNonRoot(true).
		WithSeccompProfile(seccomp)

	// Explicitly reset the identity on removal. Omitting the field can leave
	// the previous account in place through the deprecated serviceAccount alias.
	account := agent.Spec.ServiceAccountName
	if account == "" {
		account = "default"
	}
	podSpec := coreapply.PodSpec().
		WithSecurityContext(podSecurity).
		WithServiceAccountName(account).
		WithAutomountServiceAccountToken(ptr.Deref(agent.Spec.AutomountServiceAccountToken, false))
	addStorage(podSpec, container, &agent.Spec)
	addFileMounts(podSpec, container, agent.Spec.Runtime.Files)
	if c := agent.Spec.GatewayClient; c != nil && c.Enabled {
		addGatewayCredentials(podSpec, container)
	}
	podSpec.WithContainers(container)

	return podSpec
}

func addGatewayCredentials(pod *coreapply.PodSpecApplyConfiguration, container *coreapply.ContainerApplyConfiguration) {
	const name = "gateway-client"
	token := coreapply.ServiceAccountTokenProjection().
		WithAudience(agentsv1alpha1.GatewayAudience).
		WithExpirationSeconds(600).
		WithPath("token")
	ca := coreapply.ConfigMapProjection().WithName("gateway-ca").
		WithItems(coreapply.KeyToPath().WithKey("ca.crt").WithPath("ca.crt"))
	source := coreapply.ProjectedVolumeSource().WithSources(
		coreapply.VolumeProjection().WithServiceAccountToken(token),
		coreapply.VolumeProjection().WithConfigMap(ca),
	)
	pod.WithVolumes(coreapply.Volume().WithName(name).WithProjected(source))
	container.WithVolumeMounts(coreapply.VolumeMount().WithName(name).WithMountPath(gatewayMountPath).WithReadOnly(true))
}

func addStorage(pod *coreapply.PodSpecApplyConfiguration, container *coreapply.ContainerApplyConfiguration, spec *agentsv1alpha1.AgentSpec) {
	workspace := spec.Workspace
	if workspace == nil || ptr.Deref(workspace.Enabled, true) {
		limit := resource.MustParse("1Gi")
		if workspace != nil && workspace.SizeLimit != nil {
			limit = workspace.SizeLimit.DeepCopy()
		}
		scratch := coreapply.EmptyDirVolumeSource().WithSizeLimit(limit)
		pod.WithVolumes(coreapply.Volume().WithName(workspaceVolumeName).WithEmptyDir(scratch))
		container.WithVolumeMounts(coreapply.VolumeMount().WithName(workspaceVolumeName).WithMountPath(workspaceMountPath))
	}

	for _, mount := range spec.PersistentMounts {
		// Match the API's mountPath identity regardless of list order or claim name.
		digest := sha256.Sum256([]byte(mount.MountPath))
		name := fmt.Sprintf("pvc-%x", digest[:12])
		claim := coreapply.PersistentVolumeClaimVolumeSource().
			WithClaimName(mount.ClaimName).
			WithReadOnly(mount.ReadOnly)
		pod.WithVolumes(coreapply.Volume().WithName(name).WithPersistentVolumeClaim(claim))
		attachment := coreapply.VolumeMount().
			WithName(name).
			WithMountPath(mount.MountPath).
			WithReadOnly(mount.ReadOnly)
		container.WithVolumeMounts(attachment)
	}
}

func fileSources(file agentsv1alpha1.FileMount) []agentsv1alpha1.FileProjection {
	if len(file.Sources) > 0 {
		return file.Sources
	}
	return []agentsv1alpha1.FileProjection{{ConfigMapRef: file.ConfigMapRef, SecretRef: file.SecretRef}}
}

func projectedItems(source *agentsv1alpha1.FileSource) []*coreapply.KeyToPathApplyConfiguration {
	items := make([]*coreapply.KeyToPathApplyConfiguration, len(source.Items))
	for i, item := range source.Items {
		items[i] = coreapply.KeyToPath().WithKey(item.Key).WithPath(item.Path)
	}
	return items
}

func addFileMounts(
	pod *coreapply.PodSpecApplyConfiguration,
	container *coreapply.ContainerApplyConfiguration,
	files []agentsv1alpha1.FileMount,
) {
	for _, file := range files {
		// Preserve the override order of unfiltered sources.
		projected := coreapply.ProjectedVolumeSource()
		for _, source := range fileSources(file) {
			projection := coreapply.VolumeProjection()
			if ref := source.ConfigMapRef; ref != nil {
				projection.WithConfigMap(coreapply.ConfigMapProjection().WithName(ref.Name).WithItems(projectedItems(ref)...))
			} else if ref := source.SecretRef; ref != nil {
				projection.WithSecret(coreapply.SecretProjection().WithName(ref.Name).WithItems(projectedItems(ref)...))
			}
			projected.WithSources(projection)
		}

		digest := sha256.Sum256([]byte(file.MountPath))
		name := fmt.Sprintf("files-%x", digest[:12])
		pod.WithVolumes(coreapply.Volume().WithName(name).WithProjected(projected))
		mount := coreapply.VolumeMount().WithName(name).WithMountPath(file.MountPath).WithReadOnly(true)
		container.WithVolumeMounts(mount)
	}
}

func agentContainer(runtime agentsv1alpha1.AgentRuntime) *coreapply.ContainerApplyConfiguration {
	port := coreapply.ContainerPort().
		WithName(httpPortName).
		WithProtocol(corev1.ProtocolTCP).
		WithContainerPort(ptr.Deref(runtime.Port, 8080))

	tcpSocket := coreapply.TCPSocketAction().WithPort(intstr.FromString(httpPortName))
	readinessProbe := coreapply.Probe().
		WithTCPSocket(tcpSocket).
		WithPeriodSeconds(2)

	return workloadContainer(runtime).WithPorts(port).WithReadinessProbe(readinessProbe)
}

func workloadContainer(runtime agentsv1alpha1.AgentRuntime) *coreapply.ContainerApplyConfiguration {
	container := coreapply.Container().WithName("agent").WithImage(runtime.Image)
	if len(runtime.Args) > 0 {
		container.WithArgs(runtime.Args...)
	}

	if r := runtime.Resources; r != nil {
		resources := coreapply.ResourceRequirements()
		if r.Requests != nil {
			resources.WithRequests(r.Requests.DeepCopy())
		}
		if r.Limits != nil {
			resources.WithLimits(r.Limits.DeepCopy())
		}
		container.WithResources(resources)
	}

	for _, env := range runtime.Env {
		container.WithEnv(envVarForAgent(env))
	}
	for _, source := range runtime.EnvFrom {
		container.WithEnvFrom(envFromForAgent(source))
	}
	return container
}

func envVarForAgent(env corev1.EnvVar) *coreapply.EnvVarApplyConfiguration {
	variable := coreapply.EnvVar().WithName(env.Name)
	// Preserve an explicit empty literal and let Kubernetes validate conflicting inputs.
	if env.ValueFrom == nil || env.Value != "" {
		variable.WithValue(env.Value)
	}
	if env.ValueFrom != nil {
		variable.WithValueFrom(envSourceForAgent(env.ValueFrom))
	}
	return variable
}

func envSourceForAgent(source *corev1.EnvVarSource) *coreapply.EnvVarSourceApplyConfiguration {
	result := coreapply.EnvVarSource()
	if ref := source.FieldRef; ref != nil {
		field := coreapply.ObjectFieldSelector().WithFieldPath(ref.FieldPath)
		if ref.APIVersion != "" {
			field.WithAPIVersion(ref.APIVersion)
		}
		result.WithFieldRef(field)
	}
	if ref := source.ResourceFieldRef; ref != nil {
		field := coreapply.ResourceFieldSelector().WithResource(ref.Resource)
		if ref.ContainerName != "" {
			field.WithContainerName(ref.ContainerName)
		}
		if !ref.Divisor.IsZero() {
			field.WithDivisor(ref.Divisor.DeepCopy())
		}
		result.WithResourceFieldRef(field)
	}
	if ref := source.ConfigMapKeyRef; ref != nil {
		key := coreapply.ConfigMapKeySelector().WithName(ref.Name).WithKey(ref.Key)
		if ref.Optional != nil {
			key.WithOptional(*ref.Optional)
		}
		result.WithConfigMapKeyRef(key)
	}
	if ref := source.SecretKeyRef; ref != nil {
		key := coreapply.SecretKeySelector().WithName(ref.Name).WithKey(ref.Key)
		if ref.Optional != nil {
			key.WithOptional(*ref.Optional)
		}
		result.WithSecretKeyRef(key)
	}
	if ref := source.FileKeyRef; ref != nil {
		key := coreapply.FileKeySelector().WithVolumeName(ref.VolumeName).WithPath(ref.Path).WithKey(ref.Key)
		if ref.Optional != nil {
			key.WithOptional(*ref.Optional)
		}
		result.WithFileKeyRef(key)
	}
	return result
}

func envFromForAgent(source corev1.EnvFromSource) *coreapply.EnvFromSourceApplyConfiguration {
	result := coreapply.EnvFromSource()
	if source.Prefix != "" {
		result.WithPrefix(source.Prefix)
	}
	if ref := source.ConfigMapRef; ref != nil {
		config := coreapply.ConfigMapEnvSource().WithName(ref.Name)
		if ref.Optional != nil {
			config.WithOptional(*ref.Optional)
		}
		result.WithConfigMapRef(config)
	}
	if ref := source.SecretRef; ref != nil {
		secret := coreapply.SecretEnvSource().WithName(ref.Name)
		if ref.Optional != nil {
			secret.WithOptional(*ref.Optional)
		}
		result.WithSecretRef(secret)
	}
	return result
}

// createDeployment uses POST so a stale cache miss cannot overwrite another workload.
func (r *AgentReconciler) createDeployment(
	ctx context.Context, desired *appsapply.DeploymentApplyConfiguration,
) (*appsv1.Deployment, error) {
	// Create needs a concrete object. Use the same desired fields as subsequent applies.
	data, err := json.Marshal(desired)
	if err != nil {
		return nil, fmt.Errorf("encode Deployment intent: %w", err)
	}
	d := &appsv1.Deployment{}
	if err := json.Unmarshal(data, d); err != nil {
		return nil, fmt.Errorf("decode Deployment for creation: %w", err)
	}
	if err := r.Create(ctx, d, client.FieldOwner(creationManager)); err != nil {
		return nil, err
	}
	return d, nil
}

// finishDeploymentCreation can be retried after a crash between Create and Patch.
// Only transfer the fields recorded by our dedicated creation manager.
func (r *AgentReconciler) finishDeploymentCreation(ctx context.Context, d *appsv1.Deployment) error {
	patch, err := csaupgrade.UpgradeManagedFieldsPatch(d, sets.New(creationManager), workloadManager)
	if err != nil {
		return fmt.Errorf("prepare Deployment field ownership: %w", err)
	}
	if len(patch) == 0 {
		return nil
	}
	return r.Patch(ctx, d, client.RawPatch(types.JSONPatchType, patch))
}

func (r *AgentReconciler) reconcileDeployment(ctx context.Context, agent *agentsv1alpha1.Agent) (*appsv1.Deployment, error) {
	key := client.ObjectKeyFromObject(agent)
	existing := &appsv1.Deployment{}
	desired := deploymentForAgent(agent)
	err := r.Get(ctx, key, existing)
	if apierrors.IsNotFound(err) {
		// If another creator wins, Create returns AlreadyExists. Retry from the ownership check.
		existing, err = r.createDeployment(ctx, desired)
	}
	if err != nil {
		return nil, err
	}
	if !metav1.IsControlledBy(existing, agent) {
		return nil, fmt.Errorf("deployment %s is not controlled by Agent UID %s", key, agent.UID)
	}
	if !existing.DeletionTimestamp.IsZero() {
		return existing, nil
	}
	if err := r.finishDeploymentCreation(ctx, existing); err != nil {
		return nil, err
	}

	// An application-specific handler cannot coexist with the default TCP probe.
	for _, c := range existing.Spec.Template.Spec.Containers {
		if c.Name == "agent" && c.ReadinessProbe != nil && c.ReadinessProbe.TCPSocket == nil {
			desired.Spec.Template.Spec.Containers[0].ReadinessProbe = nil
		}
	}

	// Bind the write to the exact Deployment version whose ownership we checked.
	desired.WithUID(existing.UID).WithResourceVersion(existing.ResourceVersion)
	data, err := json.Marshal(desired)
	if err != nil {
		return nil, fmt.Errorf("encode Deployment apply configuration: %w", err)
	}
	// Decode the apply response into a full Deployment for status, avoiding a stale cache read.
	applied := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
	patch := client.RawPatch(types.ApplyPatchType, data)
	if err := r.Patch(ctx, applied, patch, client.FieldOwner(workloadManager), client.ForceOwnership); err != nil {
		return nil, err
	}
	return applied, nil
}

// Check only declared paths. Discovering unfiltered keys would require reading
// the referenced Secrets or ConfigMaps.
func validateFileItems(file agentsv1alpha1.FileMount) error {
	paths := sets.New[string]()
	for _, source := range fileSources(file) {
		ref := source.SecretRef
		if ref == nil {
			ref = source.ConfigMapRef
		}
		if ref == nil || (ref.Items != nil && len(ref.Items) == 0) {
			return fmt.Errorf("missing file source or empty items")
		}
		for _, item := range ref.Items {
			if paths.Has(item.Path) {
				return fmt.Errorf("duplicate output path %q", item.Path)
			}
			paths.Insert(item.Path)
		}
	}
	// The kubelet's atomic writer limits bytes. CRD maxLength counts characters.
	for _, name := range sets.List(paths) {
		if len(name) > 4096 {
			return fmt.Errorf("output path exceeds 4096 bytes")
		}
		end := 0
		for segment := range strings.SplitSeq(name, "/") {
			if len(segment) > 255 {
				return fmt.Errorf("output path component exceeds 255 bytes")
			}
			end += len(segment)
			if end < len(name) && paths.Has(name[:end]) {
				return fmt.Errorf("output path %q is both a file and a directory", name[:end])
			}
			end++
		}
	}
	return nil
}

func validateMounts(agent *agentsv1alpha1.Agent) error {
	for _, file := range agent.Spec.Runtime.Files {
		if err := validateFileItems(file); err != nil {
			return fmt.Errorf("file mount %q: %w", file.MountPath, err)
		}
	}
	// A user mount must not mask the token or its trust root.
	if c := agent.Spec.GatewayClient; c != nil && c.Enabled {
		overlaps := func(path string) bool {
			return path == gatewayMountPath || strings.HasPrefix(path, gatewayMountPath+"/") || strings.HasPrefix(gatewayMountPath, path+"/")
		}
		for _, m := range agent.Spec.PersistentMounts {
			if overlaps(m.MountPath) {
				return fmt.Errorf("persistent mount %q overlaps gateway credentials", m.MountPath)
			}
		}
		for _, f := range agent.Spec.Runtime.Files {
			if overlaps(f.MountPath) {
				return fmt.Errorf("file mount %q overlaps gateway credentials", f.MountPath)
			}
		}
	}
	// Each list has unique paths in the CRD. Check across lists before sending SSA.
	if len(agent.Spec.Runtime.Files) > 0 && len(agent.Spec.PersistentMounts) > 0 {
		paths := sets.New[string]()
		for _, m := range agent.Spec.PersistentMounts {
			paths.Insert(m.MountPath)
		}
		for _, f := range agent.Spec.Runtime.Files {
			if paths.Has(f.MountPath) {
				return fmt.Errorf("mount path %q is used by both runtime.files and persistentMounts", f.MountPath)
			}
		}
	}
	return nil
}
