# Kohort

Kohort is a Kubernetes operator for AI agents. Its namespaced `Agent` resource
describes a container image, listening port, and desired replica count.

Workload creation, service discovery, and status reporting are still under development.

## Agent configuration

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: Agent
metadata:
  name: echo
spec:
  runtime:
    image: example.invalid/echo:v1
  replicas: 2
```

The [sample manifest](config/samples/agents_v1alpha1_agent.yaml) uses a
placeholder image. The controller can process it without pulling an image.

| Field | Required | Default | Constraints |
| --- | --- | --- | --- |
| `spec.runtime.image` | Yes | — | Nonempty string |
| `spec.runtime.port` | No | 8080 | Integer from 1 to 65535 |
| `spec.replicas` | No | 1 | Nonnegative integer |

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

In another terminal, apply the sample and inspect the Agent.

```sh
export KUBECONFIG="$HOME/.kube/kohort-kind"
kubectl apply -n default -f config/samples/agents_v1alpha1_agent.yaml
kubectl get agents -n default -o wide
```

Applying the sample sets the desired replica count for `default/echo` to two.
The controller logs the image, desired replicas, and generation. The Ready
and Observed columns remain empty until the controller reports status.

Stop the controller with Ctrl-C. To delete the local cluster and its
workloads, run `task cluster:down`.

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
