# Discover and invoke an Agent with MCP

Two on-demand Agents cooperate on an offline PR check. The Planner Job uses
a short-lived ServiceAccount token to ask the gateway for the `check-pr-size`
skill. The gateway checks Planner's `invoke` permission on `pr-size` and can
submit an AgentRun on its behalf. Planner has no permission to create runs
or list AgentCards directly.

Use an existing kind cluster running the current CRDs and controller.
Update both before using the example. The gateway needs `spec.expectedAgent`
on AgentRun and Planner needs `spec.gatewayClient` on Agent. Start from the
repository root with Docker, kind, kubectl and OpenSSL 3 or newer.
Set `KIND_NAME` and `KUBECONFIG` to the same lab.
For example, if using the [Cilium lab](../README.md#domain-egress), run

```sh
export KIND_NAME=kohort-cilium
export KUBECONFIG="$HOME/.kube/$KIND_NAME"
kubectl config current-context
kubectl explain agent.spec.gatewayClient
kubectl explain agentrun.spec.expectedAgent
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
docker build -t kohort-planner:v1 examples/gateway
kind load docker-image kohort-gateway:dev kohort-pr-size:v1 kohort-planner:v1 --name "$KIND_NAME"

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
kubectl -n "$demo" wait agent/planner --for=condition=Ready --timeout=60s
kubectl -n "$demo" wait --for=create agentcard/pr-size --timeout=60s
kubectl -n "$demo" wait agentcard/pr-size --for=condition=Available --timeout=60s
```

## Search, inspect and run

The [client](check.py) lists the tools, searches by skill and tag, compares
the same search over HTTP, and prints the parameter contract. It uses the
[Planner Pod's projected token](planner.yaml) and verifies the gateway's TLS
certificate. The first Planner run only searches and describes. The second
passes `pullRequest: "kohort#42"` to the reviewer via `invoke_agent`. Each
repetition starts fresh Jobs.

```sh
show_run() {
  kubectl -n "$demo" wait "agentrun/$1" --for=jsonpath='{.status.phase}'=Succeeded --timeout=90s || return
  job=$(kubectl -n "$demo" get "agentrun/$1" -o jsonpath='{.status.jobName}')
  kubectl -n "$demo" logs "job/$job"
}
search=$(kubectl create -f examples/gateway/search.yaml -o jsonpath='{.metadata.name}')
show_run "$search"
planner=$(kubectl create -f examples/gateway/run.yaml -o jsonpath='{.metadata.name}')
show_run "$planner"
kubectl -n "$demo" get agentruns
```

There are three runs. Two belong to Planner and one belongs to the
reviewer. Planner finishes when it receives a receipt. The reviewer can still
be running. Select its name from the receipt or, in a fresh demo, use

```sh
review=$(kubectl -n "$demo" get agentruns -o jsonpath='{.items[?(@.spec.agentRef.name=="pr-size")].metadata.name}')
show_run "$review"
```

Expect `kohort#42: 106 changed lines (+82 -24), limit 100: large`.
The controller retains the Job for five minutes by default. In a longer-lived
installation, update the client trust bundle when replacing a self-signed
certificate and restart the gateway Deployment to load the new key pair.

## Clean up

Remove the binding before deleting the example namespaces. These commands
delete everything in the two namespaces created for this exercise.

```sh
kubectl delete clusterrolebinding kohort-gateway-demo-reviews
kubectl delete -f examples/gateway/namespaces.yaml
```
