# Kohort

Kohort is a declarative Kubernetes control plane for agentic workloads.
Deploy a kohort of agents from your own container images. Keep an HTTP
service running or start a Job for each request. Publish skills for discovery
and share security policies across agents.

[Helm controller](charts/kohort/README.md) · [Helm gateway](charts/kohort-gateway/README.md) · [Quickstart](docs/getting-started.md) · [API reference](docs/api.md) · [Gateway and MCP](docs/gateway.md) · [Security and networking](docs/security.md) · [Examples](examples/README.md)

## The API

Kohort provides four namespaced resources in `agents.kohort.dev/v1alpha1`.

| Resource | Purpose |
| --- | --- |
| [Agent](docs/api.md#agent) | Define the image, execution mode, runtime settings and optional discovery. |
| [AgentCard](docs/api.md#agentcard) | Discover an Agent's skills, parameters and available interfaces. Kohort publishes the card. |
| [AgentRun](docs/api.md#agentrun) | Invoke an on-demand Agent once and track its Job. |
| [SecurityProfile](docs/api.md#securityprofile) | Share container and egress settings across Agents. |

Try the [on-demand PR size check](examples/ondemand/README.md) to discover
an Agent before it has a Pod, pass it a pull request ID and read the result.
In the [MCP walkthrough](examples/gateway/README.md), a Planner Agent finds
that reviewer by skill and invokes it through the optional gateway.

The following example uses Cilium. For a first run without Cilium, start with
the [HTTP quickstart](docs/getting-started.md).

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: SecurityProfile
metadata:
  name: restricted-internet
spec:
  egress:
    mode: AllowList
    allow:
      - domain: example.com
        port: 443
---
apiVersion: agents.kohort.dev/v1alpha1
kind: Agent
metadata:
  name: restricted-echo
spec:
  runtime:
    image: kohort-echo:v2
  securityProfileRef:
    name: restricted-internet
```

This [Cilium example](examples/README.md#domain-egress) serves HTTP at
`http://restricted-echo` inside its namespace. The profile allows outbound
connections to `example.com` on TCP 443 and requires the TLS server name to match.

The [A2A example](examples/README.md#a2a-text-statistics) runs on standard kind.
Deny-all and CIDR rules require a network plugin that enforces Kubernetes
NetworkPolicy. Domain rules require [Cilium](https://cilium.io/) and
[explicit manager configuration](docs/security.md#egress-enforcement).

## What Kohort manages

- **Workloads** — Deployments and ClusterIP Services for HTTP agents, or a
  separate Job for each on-demand run.
- **Storage** — a private `/workspace` per Pod, existing PVCs, and read-only
  ConfigMap and Secret mounts.
- **Security** — non-root execution, a read-only root filesystem by default,
  opt-in ServiceAccount tokens, and inline or shared egress settings.

The API is **v1alpha1**. Use trusted images. Workloads run as ordinary Kubernetes Pods.

## License

[Apache License 2.0](LICENSE)
