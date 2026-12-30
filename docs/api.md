# API reference

Kohort serves two namespaced resources under `agents.kohort.dev/v1alpha1`.
An `Agent` defines one HTTP service. A [SecurityProfile](#securityprofile)
supplies reusable settings for any number of Agents in the same namespace.

## Agent

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: Agent
metadata:
  name: echo
spec:
  runtime:
    image: kohort-echo:v2
  replicas: 2
```

The [sample manifest](../config/samples/agents_v1alpha1_agent.yaml) runs two
replicas of a [Python HTTP echo server](../examples/echo/server.py) on port 8080.
The image is built locally and loaded into kind. No registry account or model
credentials are required.

| Field | Required | Default | Constraints |
| --- | --- | --- | --- |
| `spec.runtime.image` | Yes | — | Nonempty string |
| `spec.runtime.port` | No | 8080 | Integer from 1 to 65535 |
| `spec.runtime.env` | No | — | Kubernetes environment variables, including value references |
| `spec.runtime.files` | No | — | Read-only ConfigMap and Secret directories, keyed by mount path |
| `spec.runtime.envFrom` | No | — | Ordered ConfigMap and Secret sources |
| `spec.runtime.resources.requests` | No | — | Kubernetes resource quantities per replica |
| `spec.runtime.resources.limits` | No | — | Kubernetes resource quantities per replica |
| `spec.security` | No | [Runtime defaults](security.md) | Inline security settings, mutually exclusive with `securityProfileRef` |
| `spec.securityProfileRef.name` | No | — | Name of a SecurityProfile in the Agent namespace |
| `spec.serviceAccountName` | No | Namespace default | Existing ServiceAccount in the Agent namespace |
| `spec.automountServiceAccountToken` | No | `false` | Mount Kubernetes API credentials in workload Pods |
| `spec.workspace.enabled` | No | `true` | Mount a private scratch directory at `/workspace` |
| `spec.workspace.sizeLimit` | No | `1Gi` | Positive storage quantity per Pod |
| `spec.persistentMounts` | No | — | Existing PVCs in the Agent namespace, keyed by mount path |
| `spec.replicas` | No | 1 | Nonnegative integer |

Kohort manages requests and limits on the agent container. Omitting
`resources` leaves both maps unset in the Deployment template. Namespace
`LimitRange` defaults can still apply when Kubernetes creates each Pod.
See the [text-stats example](../examples/a2a/agent.yaml) for explicit CPU and
memory settings.

Kohort uses Server-Side Apply to reconcile Deployments. Each entry in
`env` must have a unique name. Kohort enforces the variables declared by
the Agent and preserves variables with other names added by other managers.
Removing a variable from the Agent removes it from the Deployment when
Kohort is its sole field owner. Kubernetes treats `envFrom` as one ordered
list, so changes to that list apply as a unit.

Changing a referenced ConfigMap or
Secret does not trigger a rollout. Restart the Deployment to refresh environment
variables in running workloads.

Kohort creates a Deployment and a ClusterIP Service for each Agent.
It recreates either resource after deletion.
Set the replica count, container image, and declared HTTP port on the Agent.
Kohort restores these fields if they change directly on the Deployment.
It preserves sidecars and additional ports. The image must serve HTTP on
the configured port. Kohort adds a TCP readiness probe when the agent
container lacks a probe. This checks whether a socket accepts connections.
Use an application-level check to verify the agent can handle requests.

### Storage

Each Pod gets a disk-backed `emptyDir` at `/workspace` by default. Its files
survive container restarts and disappear when the Pod is removed. The size
limit does not reserve disk space. Set `spec.workspace.enabled: false` to
keep files supplied by the image visible there or to mount a PVC at that path.

This example gives each replica 5Gi of scratch space and attaches two existing
claims to the agent container.

```yaml
spec:
  runtime:
    image: research-agent:v1
  workspace:
    sizeLimit: 5Gi
  persistentMounts:
    - claimName: research-data
      mountPath: /var/lib/agent
    - claimName: dependencies
      mountPath: /var/cache/agent
      readOnly: true
```

Kohort neither creates nor deletes PVCs. Each mount requires a unique absolute
path and defaults to writable. All replicas reference the same claims, including
during rolling updates. Choose access modes and an application concurrency model
that support the expected number of simultaneous mounts.

### Configuration files

Use `spec.runtime.files` to mount existing ConfigMaps and Secrets from the
Agent's namespace. Each key becomes a file in the specified directory.
Use `configMapRef` or `secretRef` for a single source, or list multiple
sources in the order Kubernetes should project them.

```yaml
spec:
  runtime:
    image: research-agent:v1
    files:
      - mountPath: /etc/agent/config
        sources:
          - configMapRef:
              name: defaults
          - configMapRef:
              name: overrides
      - mountPath: /run/credentials
        secretRef:
          name: agent-credentials
```

If both ConfigMaps contain `settings.json`, the file comes from `overrides`.
The last source wins regardless of its type. A Secret mount exposes every
key in that Secret to the agent container. Use a dedicated Secret and a
separate directory for credentials to avoid accidental overrides.

All referenced objects must exist for the Pod to mount the directory.
Kubernetes refreshes projected files asynchronously. Applications can reopen
the files to read new contents. Kohort does not read the objects or trigger
a rollout when their data changes.

## In-cluster access

Use the Agent name as the Service name. From the same namespace, clients
can reach the sample at `http://echo`. From another namespace, use
`http://echo.default`. Use a DNS label for the Agent name, up to 63 characters
and starting with a letter.

Kohort manages the Service selector and its single TCP port (80). Kubernetes
resolves the named target port `http` on each selected Pod and maintains
the corresponding EndpointSlices. The Service IP can change after deletion,
so clients should use DNS.

## SecurityProfile

The same fields appear under `SecurityProfile.spec` and `Agent.spec.security`.
Choose one source. Kohort rejects an Agent that sets both, even if one is empty.

| Field | Default | Meaning |
| --- | --- | --- |
| `runAsUser` | Image user | Override the Linux UID with an integer from 1 to 4294967294. The Pod must run as non-root. |
| `readOnlyRootFilesystem` | `true` | Make the agent container root filesystem read-only. Writable mounts remain writable. |
| `egress.mode` | No added restrictions | Required when `egress` is present. Choose `AllowAll`, `DenyAll` or `AllowList`. |
| `egress.allow` | Omitted | Required for `AllowList` only. Supply 1 to 256 rules. |
| `egress.allow[].domain` | — | Exact lowercase DNS name without a wildcard. Choose either `domain` or `cidr` per rule. |
| `egress.allow[].cidr` | — | IPv4 or IPv6 network prefix. |
| `egress.allow[].port` | — | Required destination TCP port, 1 to 65535. |
| `egress.allow[].tls` | `true` for domains | Require TLS with matching SNI. Invalid on CIDR rules. |

See [security and networking](security.md) for enforcement requirements and
the [sample profile](../config/samples/agents_v1alpha1_securityprofile.yaml)
for a working domain rule. The operator reports readiness on each consuming Agent.

## Agent status

```sh
kubectl get agent echo -o wide
kubectl wait --for=condition=Ready agent/echo --timeout=120s
```

Check that `status.observedGeneration` matches `metadata.generation` when
inspecting a recent spec change. The controller reports four conditions.

| Condition | Meaning when true |
| --- | --- |
| `Available` | The Service is configured and a positive requested replica count is covered by available Pods, including old revisions. |
| `Ready` | The Service is configured and the latest rollout is complete. A completed scale to zero is Ready and unavailable. |
| `DeploymentReady` | The Deployment controller has observed the current generation and the active, updated, ready and available counts all match the desired count. |
| `ServiceReady` | The owned HTTP Service is configured with a ClusterIP. |

During a rollout, `Available` can stay true while `Ready` is false. The
`ReadyPods` count includes ready Pods from both revisions and can exceed the
requested count. These conditions reflect Kubernetes state. Use
`task echo:check` to verify HTTP responses separately.

`observedGeneration` tracks the Agent's own generation. Editing a referenced
profile can change a Deployment or network policy without changing that generation.
Check the Ready condition for `SecurityProfileUnavailable` or `EgressBlocked`
and inspect the affected resources.

The generated schemas for [Agent](../config/crd/bases/agents.kohort.dev_agents.yaml)
and [SecurityProfile](../config/crd/bases/agents.kohort.dev_securityprofiles.yaml)
contain the complete validation rules.
