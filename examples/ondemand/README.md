# Check a pull request on demand

The [Agent](agent.yaml) publishes a static skill on its controller-managed
AgentCard. It runs no Pods until you submit an [AgentRun](run.yaml).
The [reviewer](review.py) uses sample diff statistics for two pull requests
so you can try it without credentials or a network connection to GitHub.

## Run in kind

[Start the local controller](../../docs/local-development.md#start-the-controller)
with the current CRDs. In another terminal at the repository root, run

```sh
export KUBECONFIG="$HOME/.kube/kohort-kind"
docker build -t kohort-pr-size:v1 examples/ondemand
kind load docker-image kohort-pr-size:v1 --name kohort-kind
kubectl apply -f examples/ondemand/agent.yaml
kubectl wait --for=condition=Ready agent/pr-size --timeout=60s
kubectl wait --for=create agentcard/pr-size --timeout=60s
kubectl get agentcard/pr-size -o yaml
```

The run supplies only `pullRequest`. Kohort sets `PULL_REQUEST=kohort#42`
and uses the integer default to pass `--max-lines=100` to the container.
Keep secrets out of run parameters. Use `create` each time so Kubernetes
generates a new run name.

```sh
run=$(kubectl create -f examples/ondemand/run.yaml -o name)
kubectl wait --for=jsonpath='{.status.phase}'=Succeeded "$run" --timeout=120s
kubectl get "$run"
run_uid=$(kubectl get "$run" -o jsonpath='{.metadata.uid}')
kubectl get pods -l "agents.kohort.dev/run-uid=$run_uid"
job=$(kubectl get "$run" -o jsonpath='{.status.jobName}')
kubectl logs "job/$job"
```

Read the logs before the default five-minute Job cleanup. A successful
review can still flag a large change.

```text
kohort#42: 106 changed lines (+82 -24), limit 100: large
```

Add `maxLines: 120` under `spec.parameters` in the run and repeat the
second block to see `within limit`. Delete each run with `kubectl delete "$run"`
and remove the Agent with `kubectl delete -f examples/ondemand/agent.yaml`.

To run the same reviewer in its own [Sandbox](../../docs/sandboxes.md),
add `spec.sandbox.runtimeClassName` to the Agent before applying it. Keep
the AgentRun unchanged. Read logs by the run UID as in the
[sandbox example](../sandbox/README.md#on-demand-worker).

## Test locally

```sh
python3 -B -m unittest discover -s examples/ondemand -v
```
