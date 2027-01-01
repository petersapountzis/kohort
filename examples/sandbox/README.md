# Run an Agent in a Sandbox

Both examples use public BusyBox images to exercise the workload lifecycle.
Use a cluster with [Agent Sandbox and an isolation runtime](../../docs/sandboxes.md#cluster-setup).
The examples assume an existing RuntimeClass named `kata`. Change
`spec.sandbox.runtimeClassName` in both Agent files to your cluster's verified
class before applying them.

From the repository root, create a namespace for the examples.

```sh
kubectl create namespace kohort-sandbox-example
ns=kohort-sandbox-example
```

## HTTP Service

The [HTTP Agent](service.yaml) writes a page to its own scratch workspace.
Kohort supplies the stable Service. Agent Sandbox creates the Pod.

```sh
kubectl -n "$ns" apply --validate=strict -f examples/sandbox/service.yaml
kubectl -n "$ns" wait --for=condition=Available agent/sandbox-http --timeout=120s
kubectl -n "$ns" get agents,sandboxes,pods,services
kubectl -n "$ns" port-forward service/sandbox-http 8080:80
```

Open [localhost:8080](http://localhost:8080/) to see the Pod's hostname.
Stop port forwarding with Ctrl-C. To pause and resume, run

```sh
kubectl -n "$ns" patch agent sandbox-http --type=merge -p '{"spec":{"replicas":0}}'
kubectl -n "$ns" wait --for=condition=Suspended sandboxes -l agents.kohort.dev/name=sandbox-http --timeout=120s
kubectl -n "$ns" patch agent sandbox-http --type=merge -p '{"spec":{"replicas":1}}'
kubectl -n "$ns" wait --for=condition=Available agent/sandbox-http --timeout=120s
```

## On-demand worker

The [worker](worker.yaml) receives the message as a positional argument and
writes it to `/workspace/message`. Only an [AgentRun](run.yaml) starts a Pod.

```sh
kubectl -n "$ns" apply --validate=strict -f examples/sandbox/worker.yaml
kubectl -n "$ns" wait --for=condition=Ready agent/sandbox-worker --timeout=90s
run=$(kubectl -n "$ns" create -f examples/sandbox/run.yaml -o name)
kubectl -n "$ns" wait --for='jsonpath={.status.phase}=Succeeded' "$run" --timeout=120s
kubectl -n "$ns" get "$run"
uid=$(kubectl -n "$ns" get "$run" -o jsonpath='{.metadata.uid}')
kubectl -n "$ns" logs -l "agents.kohort.dev/run-uid=$uid"
```

Expect `Hello from a fresh workspace`. Each new run gets its own Sandbox.
The default retention period is five minutes. Read the [storage notes](../../docs/sandboxes.md#workspace)
before sharing a claim between runs.

## Clean up

Delete the namespace only if you created it for these examples.

```sh
kubectl delete namespace kohort-sandbox-example
```
