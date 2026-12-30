# Run Kohort locally

Run a two-replica HTTP echo service without a registry account, model credentials
or Cilium. The [Taskfile](../Taskfile.yml) targets `kohort-kind` and starts the
manager with egress enforcement disabled. Use the [Cilium example](../examples/README.md#domain-egress)
for domain restrictions.

## Start the controller

Install Go 1.26.6 or later, Make, [Task](https://taskfile.dev/), Docker,
[kind](https://kind.sigs.k8s.io/), and kubectl. Start Docker, then run
the following commands from the repository root.

```sh
task cluster:up
task api:install
task run
```

These commands create or reconnect to the `kohort-kind` cluster, install
both the Agent and SecurityProfile CRDs, and start the controller in the foreground. The Taskfile uses
a dedicated kubeconfig at `~/.kube/kohort-kind`.

## Deploy the echo Agent

In another terminal, build the image, load it into kind and apply the sample
to `default/echo`. Once the Deployment is ready, run the in-cluster check.
It sends 20 requests over separate connections and prints counts by Pod.
The distribution can vary.

```sh
task echo:deploy
task inspect
kubectl --kubeconfig "$HOME/.kube/kohort-kind" -n default wait --for=condition=Ready agent/echo --timeout=120s
task echo:check
```

For local access, run `task echo:forward` and send a request from another terminal.

```sh
curl --data 'hello kohort' http://127.0.0.1:18080/echo
```

The JSON response includes the server version, Pod name, request method, path and body.
The port forward targets a single Pod. Restart it if that Pod is replaced.

## Inspect the API

```sh
export KUBECONFIG="$HOME/.kube/kohort-kind"
kubectl explain agent.spec
kubectl explain securityprofile.spec.egress
kubectl -n default get agents,deployments,services
```

See the [API reference](api.md) for readiness conditions and storage settings.
Try the [A2A example](../examples/README.md#a2a-text-statistics) in the same cluster.

## Clean up

Stop the controller with Ctrl-C. To delete the local cluster and its
workloads, run `task cluster:down`.

## Development

| Command | Purpose |
| --- | --- |
| `task build` | Regenerate code and manifests, run vet, and build `bin/manager`. |
| `task test` | Run the Go tests against an isolated API server and etcd using envtest. |
| `task api:install` | Regenerate and install both CRDs without reapplying the sample. |

The [API types](../api/v1alpha1/agent_types.go) define the schema.
The [reconciler](../internal/controller/agent_controller.go) handles Agent changes.
