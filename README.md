# Kohort

Kohort is a Kubernetes operator for AI agents. Its namespaced `Agent` resource
describes a container image, listening port, and desired replica count.

Kohort creates a Deployment and a ClusterIP Service for each Agent.
It recreates either resource after deletion.
Set the replica count, container image, and declared HTTP port on the Agent.
Kohort restores these fields if they change directly on the Deployment.
It preserves sidecars and additional ports. The image must serve HTTP on
the configured port.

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
    image: kohort-echo:v1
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

The JSON response includes the Pod name, request method, path and body.
The port forward targets a single Pod. Restart it if that Pod is replaced.
Use Deployment readiness to check availability while Agent status reporting
is in development.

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
