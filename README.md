# Kohort

**Kubernetes-native infrastructure for AI agent workloads.**

Kohort gives platform teams a Kubernetes API for running agents as long-lived
services or independent tasks. Bring a container image built with your choice
of language, framework and model provider. The image runs the agent's reasoning
loop and tools. Kohort manages compute, networking and workspace lifecycle.

> **Implementation status** — The API below describes the target design.
> The current controller supports HTTP service Agents. See [Run locally](#run-locally)
> for a working example. Use trusted images only. Sandbox isolation is pending.

## Execution model

An `Agent` defines how to run a workload. An `AgentRun` requests one execution
of an on-demand Agent. A CI pipeline, an automation service or a developer
can submit the same resource through the Kubernetes API.

| Mode | Lifetime | Kubernetes resources | How callers interact |
| --- | --- | --- | --- |
| Service | Runs until scaled down or deleted | Deployment and ClusterIP Service | Send requests to a stable DNS name |
| OnDemand | Starts when a run is submitted and exits on completion | Job or sandbox per AgentRun | Submit a task and watch its status |

### Serve an agent

Use the default service mode for an agent that handles requests over HTTP.
This [text statistics agent](examples/a2a/agent.yaml) implements A2A in
its own image. Kohort routes traffic through a Kubernetes Service, so other
HTTP protocols work too.

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: Agent
metadata:
  name: text-stats
  namespace: default
spec:
  runtime:
    image: kohort-text-stats:v1
    resources:
      requests:
        cpu: 250m
        memory: 128Mi
      limits:
        cpu: "1"
        memory: 512Mi
```

### Define an on-demand agent

A team can publish a code review runtime once and reuse it across repositories.
The definition sets the image, per-run resources and execution policy.
An idle definition consumes no dedicated Pods.

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: Agent
metadata:
  name: code-reviewer
spec:
  executionMode: OnDemand
  runtime:
    image: registry.example.com/agents/code-reviewer:v1
    resources:
      requests:
        cpu: 500m
        memory: 1Gi
      limits:
        cpu: "2"
        memory: 4Gi
  sandboxProfileRef:
    name: restricted
```

### Submit a task

A pull request workflow can create an `AgentRun` for each revision. Each
run gets its own process, reasoning context and workspace. Concurrent
reviews can modify their checkouts independently.

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: AgentRun
metadata:
  generateName: review-
spec:
  agentRef:
    name: code-reviewer
  task:
    instruction: Review the checkout for breaking API changes and write a report.
  workspace:
    git:
      repository: https://github.com/petersapountzis/kohort.git
      revision: 44f1ac0dd727689fc7f97a9f9fcb4478ac4711ca
    ephemeral:
      size: 2Gi
  timeoutSeconds: 900
```

Kohort resolves the Agent configuration at the start of each run so later
edits apply to future runs. The run controller provisions the workspace,
starts the runtime and tracks completion. Callers watch `AgentRun.status`
for progress, failure reasons and artifact references. The runtime writes
the report to artifact storage before the workspace is reclaimed.

## Architecture

```text
Kubernetes API
  ├── Agent (Service)
  │     ├── Deployment ──► Agent Pods
  │     └── Service ─────► HTTP endpoint
  │
  └── AgentRun ──────────► Agent (OnDemand)
        └── Job or sandbox
              ├── Agent runtime
              └── Per-run workspace
```

The caller decides which tasks to submit and how to use the results.
The operator reconciles Kubernetes resources for each workload. Platform
teams define isolation policies through sandbox profiles, independently
of the agent image.

## Run locally

Install Go 1.26 or later, Make, [Task](https://taskfile.dev/), Docker,
[kind](https://kind.sigs.k8s.io/), and kubectl. Start Docker, then run
the following commands from the repository root.

```sh
task cluster:up
task api:install
task run
```

These commands create or reconnect to the `kohort-kind` cluster, install
the Agent CRD, and start the controller in the foreground. The Taskfile uses
a dedicated kubeconfig at `~/.kube/kohort-kind`.

In another terminal, build the image, load it into kind and apply the sample
to `default/echo`. Once the Deployment is ready, run the in-cluster check.
It sends 20 requests over separate connections and prints counts by Pod.
The distribution can vary.

```sh
task echo:deploy
task inspect
task echo:check
```

For local access, run `task echo:forward` and send a request from another terminal.

```sh
curl --data 'hello kohort' http://127.0.0.1:18080/echo
```

The JSON response includes the server version, Pod name, request method, path and body.
The port forward targets a single Pod. Restart it if that Pod is replaced.

Stop the controller with Ctrl-C. To delete the local cluster and its
workloads, run `task cluster:down`.

## Service Agent API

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

The [sample manifest](config/samples/agents_v1alpha1_agent.yaml) runs two
replicas of a [Python HTTP echo server](examples/echo/server.py) on port 8080.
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
| `spec.serviceAccountName` | No | Namespace default | Existing ServiceAccount in the Agent namespace |
| `spec.automountServiceAccountToken` | No | `false` | Mount Kubernetes API credentials in workload Pods |
| `spec.workspace.enabled` | No | `true` | Mount a private scratch directory at `/workspace` |
| `spec.workspace.sizeLimit` | No | `1Gi` | Positive storage quantity per Pod |
| `spec.persistentMounts` | No | — | Existing PVCs in the Agent namespace, keyed by mount path |
| `spec.replicas` | No | 1 | Nonnegative integer |

Kohort manages requests and limits on the agent container. Omitting
`resources` leaves both maps unset in the Deployment template. Namespace
`LimitRange` defaults can still apply when Kubernetes creates each Pod.
See the [text-stats example](examples/a2a/agent.yaml) for explicit CPU and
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
      mountPath: /root/.cache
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

## A2A example

The [text statistics agent](examples/a2a/server.py) uses the Python A2A SDK
to expose a single deterministic skill over A2A 1.0 JSON-RPC. It accepts text
and replies with word and character counts. It requires no model credentials.
This example has no authentication or durable task storage. Use it in a
trusted local cluster.

With the controller running, use the following commands from the repository root.
The local test requires uv and Python 3.13.

```sh
task a2a:test
task a2a:deploy
task a2a:check
```

The [check](examples/a2a/check.py) runs inside the sample Pod. It reads
`/.well-known/agent-card.json` from the Service, verifies the advertised
interface and sends `hello kohort` using `SendMessage`. The expected reply
is `Words: 2. Characters: 12.`

The [sample](examples/a2a/agent.yaml) uses the name `text-stats`, namespace
`default` and cluster domain `cluster.local`. The Dockerfile sets `A2A_URL`
to match these settings. The example client handles discovery. The operator
manages the Deployment and Service without fetching Agent Cards.

## Security

Set `spec.serviceAccountName` to run the workload under an existing ServiceAccount
in the Agent's namespace. If omitted or cleared, Kohort selects the
namespace's `default` account. A missing account prevents Pod creation.
Kohort does not create ServiceAccounts or RBAC bindings.

Automatic token mounting is disabled by default. For a workload that calls the
Kubernetes API, select a least-privileged account and opt in explicitly.

```yaml
spec:
  serviceAccountName: diagnostics-agent
  automountServiceAccountToken: true
  runtime:
    image: diagnostics-agent:v1
```

Kohort sets the flag on the Pod template, overriding the ServiceAccount's
automount setting. Clearing the flag restores `false`. Kubernetes handles
token projection and rotation. The account's existing permissions still apply.

Users who can create or edit Agents can select any ServiceAccount in the
namespace unless admission policy restricts that choice. Only grant those
permissions to users trusted to run workloads under those identities.
This operator does not isolate untrusted code.

### Reusable security profiles

A namespaced `SecurityProfile` stores the same settings as `Agent.spec.security`.
For example, several Agents can share a read-only root filesystem and deny outbound
connections with one profile.

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: SecurityProfile
metadata:
  name: offline
spec:
  readOnlyRootFilesystem: true
  egress:
    mode: DenyAll
---
apiVersion: agents.kohort.dev/v1alpha1
kind: Agent
metadata:
  name: offline-echo
spec:
  runtime:
    image: kohort-echo:v2
  securityProfileRef:
    name: offline
```

Choose either `securityProfileRef` or inline `security`. Omitting both retains
the usual Agent defaults. The reference resolves only in the Agent's namespace.
Service accounts and API credential settings stay on the Agent.

Editing a profile requeues every Agent referencing it. A missing, deleting or
unreadable profile blocks startup and requests zero replicas for an existing
Deployment. Check the Agent's Ready condition for `SecurityProfileUnavailable`.
Restoring the profile allows reconciliation to resume.

Restrict profile write access to trusted users. Profiles are optional, so a
cluster that requires specific profiles must also enforce that choice at admission.
Install the profile CRD and updated manager RBAC before rolling out the controller.
Wait for the new controller to be active before submitting references.

### Domain egress

On a Cilium cluster with DNS policy enforcement, the L7 proxy and policy validation
enabled, start the manager with `--network-policy-enabled --cilium-enabled`.
Kohort checks for the Cilium API at startup. The DNS rule assumes cluster DNS
Pods labeled `k8s-app: kube-dns` in `kube-system`.

```yaml
spec:
  security:
    egress:
      mode: AllowList
      allow:
        - domain: api.example.com
          port: 443
        - domain: legacy.example.com
          port: 8080
          tls: false
```

By default, each domain rule requires a TLS handshake with the matching server
name (SNI) on any TCP port. This also applies to existing rules when the controller
upgrades. Set `tls: false` for plaintext TCP or clients that omit SNI. This removes
the handshake check and retains DNS-based address and port filtering. CIDR rules
do not accept `tls`. SNI is supplied by the client. Applications still need to
verify certificates, and this policy does not inspect encrypted HTTP headers.

## Development

| Command | Purpose |
| --- | --- |
| `task build` | Regenerate code and manifests, run vet, and build `bin/manager`. |
| `task test` | Run the Go tests against an isolated API server and etcd using envtest. |
| `task api:install` | Regenerate and install the CRD without reapplying the sample. |

The [API types](api/v1alpha1/agent_types.go) define the schema.
The [reconciler](internal/controller/agent_controller.go) handles Agent changes.

## License

Kohort is licensed under the [Apache License 2.0](LICENSE).
