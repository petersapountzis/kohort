# Kohort

Kohort is a Kubernetes operator for AI agents. Its namespaced `Agent` resource
describes a container image, listening port, and desired replica count.

Kohort creates a Deployment and a ClusterIP Service for each Agent.
It recreates either resource after deletion.
Set the replica count, container image, and declared HTTP port on the Agent.
Kohort restores these fields if they change directly on the Deployment.
It preserves sidecars and additional ports. The image must serve HTTP on
the configured port. Kohort adds a TCP readiness probe when the agent
container lacks a probe. This checks whether a socket accepts connections.
Use an application-level check to verify the agent can handle requests.

Workload Pods have automatic service account token mounting disabled.
Only grant Agent creation to users trusted to run containers in that namespace.
This operator does not isolate untrusted code.

## In-cluster access

Use the Agent name as the Service name. From the same namespace, clients
can reach the sample at `http://echo`. From another namespace, use
`http://echo.default`. Use a DNS label for the Agent name, up to 63 characters
and starting with a letter.

Kohort manages the Service selector and its single TCP port (80). Kubernetes
resolves the named target port `http` on each selected Pod and maintains
the corresponding EndpointSlices. The Service IP can change after deletion,
so clients should use DNS.

## Agent configuration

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
| `spec.runtime.envFrom` | No | — | Ordered ConfigMap and Secret sources |
| `spec.runtime.resources.requests` | No | — | Kubernetes resource quantities per replica |
| `spec.runtime.resources.limits` | No | — | Kubernetes resource quantities per replica |
| `spec.replicas` | No | 1 | Nonnegative integer |

Kohort manages requests and limits on the agent container. Omitting
`resources` leaves both maps unset in the Deployment template. Namespace
`LimitRange` defaults can still apply when Kubernetes creates each Pod.
See the [text-stats example](examples/a2a/agent.yaml) for explicit CPU and
memory settings.

Kohort reconciles the entire `env` and `envFrom` lists on the agent container.
Entries added directly to the Deployment template are removed on reconciliation,
including when the Agent omits these fields. Changing a referenced ConfigMap or
Secret does not trigger a rollout. Restart the Deployment to refresh environment
variables in running workloads.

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
