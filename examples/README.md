# Examples

Run commands from the repository root. The HTTP and A2A examples use the
[local kind setup](../docs/local-development.md). The domain example requires
a separate cluster with Cilium configured for DNS and TLS policy enforcement.

## HTTP echo

The [echo manifest](../config/samples/agents_v1alpha1_agent.yaml) runs two
replicas of a [Python HTTP server](echo/server.py). Start the local controller,
then run the following commands.

```sh
task echo:deploy
kubectl --kubeconfig "$HOME/.kube/kohort-kind" -n default wait --for=condition=Ready agent/echo --timeout=120s
task echo:check
```

The check sends 20 requests through the Service and prints counts by Pod.

## On-demand PR size check

[Register a reviewer and run it twice](ondemand/README.md). Discover its
skill and parameter defaults on an AgentCard, submit a pull request ID
and inspect the Job logs. The example uses offline data.

## Kubernetes Agent Sandbox

[Run the HTTP Service and one-off worker](sandbox/README.md) using the
cluster's sandbox runtime. Both examples use public images and write to
`/workspace` inside the Agent container.

## Gateway and MCP

[Run the Planner example](gateway/README.md) to search AgentCards, inspect
public parameters and invoke an on-demand Agent over authenticated HTTPS.
The example uses an existing kind cluster.

## A2A text statistics

The [text statistics agent](a2a/server.py) uses the Python A2A SDK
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

The [check](a2a/check.py) runs inside the sample Pod. It reads
`/.well-known/agent-card.json` from the Service, verifies the advertised
interface and sends `hello kohort` using `SendMessage`. The expected reply
is `Words: 2. Characters: 12.`

The [sample](a2a/agent.yaml) uses the name `text-stats`, namespace
`default` and cluster domain `cluster.local`. The Dockerfile sets `A2A_URL`
to match these settings. The client and the controller both
read the runtime card. A manager running inside the cluster can reach the
ClusterIP and publish `agentcard/text-stats`. A manager running on a host
without a route to the Service network will retry discovery. The in-Pod
check still works. Use [static discovery](../docs/api.md#agentcard) to
publish a card without a live fetch.

## Domain egress

Use a [Cilium-enabled kind cluster](https://docs.cilium.io/en/stable/installation/kind/)
with [DNS enforcement, the L7 proxy and policy validation](../docs/security.md#domain-egress).
These commands assume a cluster named `kohort-cilium` with a dedicated kubeconfig.
The standard `task cluster:up` setup does not install Cilium.

If the cluster already runs Kohort with both flags enabled, skip to the probe.
Otherwise, verify the context is `kind-kohort-cilium`, then install the CRDs and
run one local controller from the repository root. Leave this terminal open.

```sh
export KUBECONFIG="$HOME/.kube/kohort-cilium"
kubectl config current-context
kubectl --context kind-kohort-cilium apply -f config/crd/bases
kubectl --context kind-kohort-cilium wait --for=condition=Established \
  crd/agents.agents.kohort.dev crd/securityprofiles.agents.kohort.dev --timeout=60s
go run ./cmd --health-probe-bind-address=0 --network-policy-enabled --cilium-enabled
```

### Run the probe

The [profile](../config/samples/agents_v1alpha1_securityprofile.yaml) permits
`example.com` on TCP 443 with matching TLS SNI. The [Agent](egress/agent.yaml)
references that profile in the same namespace. The probe sends a public HTTPS
request from the echo container.

```sh
export KUBECONFIG="$HOME/.kube/kohort-cilium"
kubectl config current-context
docker build -t kohort-echo:v2 examples/echo
kind load docker-image kohort-echo:v2 --name kohort-cilium
kubectl -n default apply -f config/samples/agents_v1alpha1_securityprofile.yaml
kubectl -n default apply -f examples/egress/agent.yaml
kubectl -n default wait --for=condition=Ready agent/restricted-echo --timeout=120s
kubectl -n default get networkpolicy,ciliumnetworkpolicy,agent
kubectl -n default exec deploy/restricted-echo -- python -B -c 'import urllib.request; print(urllib.request.urlopen("https://example.com", timeout=10).status)'
```

Expect HTTP 200 when the cluster can reach the public internet. To check DNS
filtering, try a hostname outside the allowlist.

```sh
kubectl -n default exec deploy/restricted-echo -- python -B -c 'import socket; print(socket.gethostbyname("example.org"))'
```

Expect a name resolution error. Compare with an unrestricted Pod to rule out a
general DNS outage. If the Agent stays blocked, inspect `kubectl -n default
describe agent restricted-echo` and the Cilium policy's `Valid` condition.

To clean up, delete the Agent with `kubectl -n default delete -f examples/egress/agent.yaml`.
Delete the sample profile only if no other Agents use it.
