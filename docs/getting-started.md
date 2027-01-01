# Run your first Agent

[Install the controller](../charts/kohort/README.md) and choose a namespace
where you can create Agents and AgentRuns. This example uses a public BusyBox
image to show the execution lifecycle without model credentials.

## Register a worker

```sh
kubectl create namespace kohort-demo
kubectl -n kohort-demo apply -f - <<'YAML'
apiVersion: agents.kohort.dev/v1alpha1
kind: Agent
metadata:
  name: hello
spec:
  execution:
    mode: OnDemand
  security:
    runAsUser: 65532
  runtime:
    image: docker.io/library/busybox:1.37.0
    args: ["/bin/echo", "Hello from Kohort"]
YAML
kubectl -n kohort-demo wait --for=condition=Ready agent/hello --timeout=90s
```

The Agent is ready to accept work. It has no running Pod.

## Start a Job and read its output

```sh
run=$(kubectl -n kohort-demo create -o name -f - <<'YAML'
apiVersion: agents.kohort.dev/v1alpha1
kind: AgentRun
metadata:
  generateName: hello-
spec:
  agentRef:
    name: hello
YAML
)
kubectl -n kohort-demo wait --for=jsonpath='{.status.phase}'=Succeeded "$run" --timeout=120s
job=$(kubectl -n kohort-demo get "$run" -o jsonpath='{.status.jobName}')
kubectl -n kohort-demo logs "job/$job"
```

Expect `Hello from Kohort`. Repeat the second block to start another Job.
For failures, inspect `kubectl -n kohort-demo describe "$run"` and the
[on-demand guide](on-demand.md).

Remove the dedicated demo namespace with `kubectl delete namespace kohort-demo`.
See [local development](local-development.md) to build the controller from source.
