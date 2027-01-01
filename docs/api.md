# API reference

All four resources use `agents.kohort.dev/v1alpha1`. References stay in the
same namespace. An [Agent](#agent) defines the workload. A [SecurityProfile](#securityprofile)
can supply shared settings. Discover skills on a generated [AgentCard](#agentcard)
and submit an [AgentRun](#agentrun) for a single on-demand invocation.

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
| `spec.execution.mode` | No | `Service` | `Service` for HTTP, `OnDemand` for a finite invocation |
| `spec.sandbox.runtimeClassName` | No | Off | Required inside `sandbox`. Existing [RuntimeClass for Agent Sandbox](sandboxes.md#cluster-setup) |
| `spec.discovery` | No | Off | Choose `static` or `protocol: A2A` for [discovery](#agentcard) |
| `spec.parameters` | No | — | Up to 64 [typed inputs](on-demand.md#parameter-binding) for OnDemand |
| `spec.runtime.args` | No | Image defaults | Ordered arguments passed to the image entrypoint |
| `spec.runtime.image` | Yes | — | Nonempty string |
| `spec.runtime.port` | No | 8080 | Service port on the container, 1 to 65535 |
| `spec.runtime.env` | No | — | Kubernetes environment variables, including value references |
| `spec.runtime.files` | No | — | Read-only ConfigMap and Secret directories, keyed by mount path |
| `spec.runtime.envFrom` | No | — | Ordered ConfigMap and Secret sources |
| `spec.runtime.resources.requests` | No | — | Kubernetes resource quantities per replica |
| `spec.runtime.resources.limits` | No | — | Kubernetes resource quantities per replica |
| `spec.security` | No | [Runtime defaults](security.md) | Inline security settings, mutually exclusive with `securityProfileRef` |
| `spec.securityProfileRef.name` | No | — | Name of a SecurityProfile in the Agent namespace |
| `spec.serviceAccountName` | No | Namespace default | Existing ServiceAccount in the Agent namespace |
| `spec.gatewayClient.enabled` | No | `false` | Project a gateway token and the `gateway-ca` ConfigMap at `/var/run/kohort`. Requires an explicit, non-default ServiceAccount. |
| `spec.automountServiceAccountToken` | No | `false` | Mount Kubernetes API credentials in workload Pods |
| `spec.workspace.enabled` | No | `true` | Mount a private scratch directory at `/workspace` |
| `spec.workspace.sizeLimit` | No | `1Gi` | Positive storage quantity per Pod |
| `spec.persistentMounts` | No | — | Existing PVCs in the Agent namespace, keyed by mount path |
| `spec.replicas` | No | 1 | Nonnegative integer, ignored for OnDemand |

Kohort manages requests and limits on the agent container. Omitting
`resources` leaves both maps unset in the Pod template. Namespace
`LimitRange` defaults can still apply when Kubernetes creates each Pod.
See the [text-stats example](../examples/a2a/agent.yaml) for explicit CPU and
memory settings.

An OnDemand Agent needs an image that performs one task and exits. It has
no Deployment or Service. Switching to OnDemand drains the previous Service
workload. At zero replicas a Service Agent keeps its ClusterIP Service.

### Sandboxes

Set `spec.sandbox.runtimeClassName` to run the Agent image inside a
[Kubernetes Agent Sandbox](sandboxes.md). For a Service, Kohort manages
one Sandbox per replica and suspends them at zero replicas. For OnDemand,
each AgentRun gets its own Sandbox. Both modes keep the Agent's storage,
identity and security settings. OnDemand parameters work as usual.

Kohort manages the entire Sandbox Pod template. Changing it replaces the
affected Service Sandboxes. The Deployment-specific merge behavior below
applies only to the default Service backend.

### Service workloads

Kohort uses Server-Side Apply to reconcile Deployments. Each entry in
`env` must have a unique name. Kohort enforces the variables declared by
the Agent and preserves variables with other names added by other managers.
Removing a variable from the Agent removes it from the Deployment when
Kohort is its sole field owner. Kubernetes treats `envFrom` as one ordered
list, so changes to that list apply as a unit.

Changing a referenced ConfigMap or
Secret does not trigger a rollout. Restart the Deployment to refresh environment
variables in running workloads.

By default, Kohort creates a Deployment and a ClusterIP Service for each Service Agent.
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
Agent's namespace. Use `configMapRef` or `secretRef` for a single source,
or list multiple sources in projection order. Every mount is read-only.

**Upgrade before using `items`.** This field is unavailable in `v0.1.0-alpha.1`.
Upgrade the Agent CRD and finish rolling out the matching controller first.
An older CRD can discard the selection, and an older controller can mount
every key. Use strict validation and check the rendered Pod template before
using real credentials. For a source install, set `image.repository` and
`image.tag` to a matching build as described in the
[chart guide](https://github.com/petersapountzis/kohort/blob/main/charts/kohort/README.md#installing-from-a-source-checkout).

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
          name: reviewer-github
          items:
            - key: access-token
              path: github/token
```

The Agent sees only `access-token` from this Secret, at
`/run/credentials/github/token`. Use `items` on either kind of reference,
including inside `sources`. Each entry requires a key and a relative file
path beneath the mount. Absolute paths, empty segments and traversal are
invalid. Replace the list as a unit. An empty list is rejected. **Omitting
`items` exposes all keys**, including keys added later.

Explicit output paths must be unique within each mount, even across
sources. A file cannot also be a directory. Keep each path within 4096
bytes and each component within 255 bytes. If Kohort detects conflicting
paths during reconciliation, it blocks new runs and stops the affected
Service workload until corrected. If Kubernetes rejects the edit at admission,
the previous Agent definition stays in effect.

Kohort cannot check the filenames of unfiltered sources. If both unfiltered
ConfigMaps contain `settings.json`, the file comes from `overrides`.
Use distinct output paths and a dedicated Secret per credential boundary.
The [credential policy](security.md#restrict-credentials-on-agents) grants
access by object name. An author with `use` can select other keys in that
object.

A missing object or selected key prevents a new Pod from mounting the volume.
During a [stalled Deployment rollout](https://kubernetes.io/docs/concepts/workloads/controllers/deployment/#failed-deployment),
old Pods can retain broader access. To narrow access without overlap, set the
Service Agent's `spec.replicas` to zero and wait for its Pods to terminate
before changing the selection and scaling back up. Existing runs keep their
original selection.

Kubernetes refreshes projected files asynchronously. Applications can reopen
the files to read new contents. Kohort does not read the objects or trigger
a rollout when their data changes.

## In-cluster access

In Service mode, use the Agent name as the Service name. From the same namespace, clients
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
inspecting a recent spec change. For OnDemand, `Ready` and `Available` indicate registration
for new runs. A missing profile or invalid template blocks registration.
A registered Agent can still fail at execution time, for example if its image
cannot be pulled. A Service reports `DeploymentReady` or `SandboxReady`
alongside `Available`, `Ready` and `ServiceReady`.

| Condition | Meaning when true |
| --- | --- |
| `Available` | The Service is configured and a positive requested replica count is covered by available Pods, including old revisions. |
| `Ready` | The Service is configured and the latest rollout is complete. A completed scale to zero is Ready and unavailable. |
| `DeploymentReady` | The Deployment controller has observed the current generation and the active, updated, ready and available counts all match the desired count. |
| `SandboxReady` | The requested Sandboxes report current readiness, or all are suspended at zero replicas. |
| `ServiceReady` | The owned HTTP Service is configured with a ClusterIP. |

During a Deployment rollout, `Available` can stay true while `Ready` is false. The
`ReadyPods` count includes ready Pods from both revisions and can exceed the
requested count. These conditions reflect Kubernetes state. Use
`task echo:check` to verify HTTP responses separately.

`observedGeneration` tracks the Agent's own generation. Editing a referenced
profile can change a workload or network policy without changing that generation.
Check the Ready condition for `SecurityProfileUnavailable` or `EgressBlocked`
and inspect the affected resources.

## AgentCard

Omit `spec.discovery` to keep an Agent out of the catalog. To publish all its
skills on one same-name card, choose one source on the Agent.

- [Static](../examples/ondemand/agent.yaml) uses `spec.discovery.static` with
  `description` and a nonempty `skills` list. Every skill needs a unique `id`
  and a `name`. This works without Pods. OnDemand supports only this source
  and cannot advertise Service interfaces.
- [Runtime](../examples/a2a/agent.yaml) sets `spec.discovery.protocol: A2A`.
  Once a Service Agent is available, Kohort reads `/.well-known/agent-card.json`
  from the owned ClusterIP. The manager needs network access to that IP.
  It refreshes on reconciliation and every five minutes. A failed first fetch
  leaves no card. A failed refresh retains known skills and marks the card
  unavailable. Scaling to zero retains the last known skills.

Service cards may advertise A2A 1.0 interfaces in preference order. Static
interfaces declare `protocolBinding` (`JSONRPC`, `GRPC` or `HTTP+JSON`),
`protocolVersion: "1.0"` and a `path` (default `/`). Include the agent `version`,
`defaultInputModes` and `defaultOutputModes`. Runtime interfaces must point to
the managed Service at `http://<agent>.<namespace>.svc.cluster.local`.
Kohort reports resolved URLs in `status.supportedInterfaces`.

`spec.agentRef.name` identifies the Agent. `spec.parameters` publishes its
input contract, including defaults. Check `status.executionMode` and the
`Available` condition before invoking. Catalog visibility grants no permissions.

The optional [gateway](gateway.md) exposes permitted cards over HTTP and MCP.
Call `search_agents` to find a skill and `describe_agent` to read its inputs.

Kohort owns the card, repairs changes and removes it when discovery is disabled.
Edit the Agent to change its card. The supplied card roles are read-only.
When upgrading from manual cards, move the definition to the Agent and remove
the old card after checking its ownership. The controller refuses to overwrite
a card owned outside that Agent. Review custom RBAC bindings separately.

## AgentRun

[Run an Agent](on-demand.md) by creating a new immutable request. The target
is an OnDemand Agent in the same namespace. Discovery is optional.

| Field | Default | Meaning |
| --- | --- | --- |
| `spec.agentRef.name` | Required | Registered Agent to run |
| `spec.expectedAgent` | Resolve during preparation | Optional `uid` and `generation` pair. Gateway requests set both. A mismatch fails with `AgentChanged` before workload creation. |
| `spec.parameters` | Empty | Up to 64 non-secret string, integer or boolean inputs |
| `spec.timeoutSeconds` | 600 | Workload deadline from 1 to 86400 seconds |
| `spec.ttlSecondsAfterFinished` | 300 | Keep the Job or Sandbox and its policies for 0 to 604800 seconds after completion |

`status.phase` is `Pending`, `Running`, `Succeeded` or `Failed`. Inspect
`reason` and `message` for details. The status records the Agent UID and
generation, start and finish times, and the workload identity. The default
backend sets `status.jobName` and `status.jobUID`. Sandboxed runs pin
`status.sandboxName` during preparation and set `status.sandboxUID` at creation.
The run record remains until deleted.

See the [generated schemas](../config/crd/bases/) for admission rules.
The controller also checks templates, parameter types and workload readiness.
