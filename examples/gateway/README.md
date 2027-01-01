# Discover and invoke an Agent with MCP

This lab runs two Pods in separate namespaces. Planner uses a short-lived
ServiceAccount token to ask the gateway for an Agent with the `check-pr-size`
skill. The gateway checks Planner's `invoke` permission on `pr-size` and can
submit an AgentRun on its behalf. Planner has no permission to create runs
or list AgentCards directly.

Use an existing kind cluster with the four Kohort CRDs and the controller
running. Start from the repository root with Docker, kind, kubectl and
OpenSSL 3 or newer. Set `KIND_NAME` and `KUBECONFIG` to the same lab.
For example, if using the [Cilium lab](../README.md#domain-egress), run

```sh
export KIND_NAME=kohort-cilium
export KUBECONFIG="$HOME/.kube/$KIND_NAME"
kubectl config current-context
kubectl get crd agentruns.agents.kohort.dev
```

Expect `kind-kohort-cilium` for that example. Use a trusted development
cluster where the two namespaces in [namespaces.yaml](namespaces.yaml) and
the `kohort-gateway-demo-reviews` ClusterRoleBinding do not exist. The
[RBAC manifest](rbac.yaml) grants the gateway the built-in
`system:auth-delegator` role for Kubernetes token and permission reviews.
Agent access is scoped to the demo namespace. The demo label also opts into
the [optional direct submission check](../../docs/security.md#require-permission-for-a-specific-agent)
if installed. This exercise does not install that cluster-wide policy.

## Start the lab

```sh
docker build --build-arg COMPONENT=gateway -t kohort-gateway:dev .
docker build -t kohort-pr-size:v1 examples/ondemand
kind load docker-image kohort-gateway:dev kohort-pr-size:v1 --name "$KIND_NAME"

sys=kohort-gateway-system
demo=kohort-gateway-demo
kubectl create -f examples/gateway/namespaces.yaml
kubectl create -f examples/gateway/rbac.yaml
```

Create a one-day self-signed certificate for this demo. The private key
stays with the gateway. The client receives only the public certificate.

```sh
(
  set -eu
  umask 077
  certdir=$(mktemp -d)
  trap 'rm -f "$certdir/tls.key" "$certdir/tls.crt"; rmdir "$certdir"' EXIT
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 \
    -nodes -days 1 -subj "/CN=gateway.kohort-gateway-system.svc" \
    -addext "subjectAltName=DNS:gateway.kohort-gateway-system.svc" \
    -keyout "$certdir/tls.key" -out "$certdir/tls.crt"
  kubectl -n "$sys" create secret tls gateway-tls \
    --cert="$certdir/tls.crt" --key="$certdir/tls.key"
  kubectl -n "$demo" create configmap gateway-ca --from-file="ca.crt=$certdir/tls.crt"
)
kubectl create -f examples/gateway/gateway.yaml -f examples/gateway/planner.yaml
kubectl -n "$demo" create -f examples/ondemand/agent.yaml
kubectl -n "$sys" rollout status deploy/gateway --timeout=120s
kubectl -n "$demo" wait pod/planner --for=condition=Ready --timeout=60s
kubectl -n "$demo" wait --for=create agentcard/pr-size --timeout=60s
kubectl -n "$demo" wait agentcard/pr-size --for=condition=Available --timeout=60s
```

## Search, inspect and run

The [client](check.py) lists the tools, searches by skill and tag, compares
the same search over HTTP, and prints the parameter contract. It uses the
[Planner Pod's projected token](planner.yaml) and verifies the gateway's TLS
certificate. The first command only reads. The second creates a new run each time.

```sh
kubectl -n "$demo" exec -i planner -- python -B - < examples/gateway/check.py
kubectl -n "$demo" exec -i planner -- python -B - --invoke < examples/gateway/check.py
```

Use the name from the `invoke_agent` receipt to follow that run. In a fresh
demo with just one request, the following commands select it automatically.

```sh
run=$(kubectl -n "$demo" get agentruns -o jsonpath='{.items[0].metadata.name}')
kubectl -n "$demo" wait "agentrun/$run" --for=jsonpath='{.status.phase}'=Succeeded --timeout=90s
job=$(kubectl -n "$demo" get "agentrun/$run" -o jsonpath='{.status.jobName}')
kubectl -n "$demo" logs "job/$job"
```

Expect `kohort#42: 106 changed lines (+82 -24), limit 100: large`.
The controller retains the Job for five minutes by default.

## Clean up

Remove the binding before deleting the example namespaces. These commands
delete everything in the two namespaces created for this exercise.

```sh
kubectl delete clusterrolebinding kohort-gateway-demo-reviews
kubectl delete -f examples/gateway/namespaces.yaml
```
