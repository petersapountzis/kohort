# Kohort

Deploy a kohort of agents to your Kubernetes cluster and manage their security
policies in one place. Bring your own container images. Kohort runs each agent
as a long-lived HTTP service with a stable in-cluster endpoint and a workspace
per Pod. Use a shared security profile to control how your agents run and
which destinations they can reach.

[Quickstart](docs/getting-started.md) · [API reference](docs/api.md) · [Security and networking](docs/security.md) · [Examples](examples/README.md)

## The API

Kohort provides two namespaced resources in `agents.kohort.dev/v1alpha1`.
An **Agent** runs a service. A **SecurityProfile** lets several Agents share
container and egress settings. Editing a profile reconciles every Agent that
references it.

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

- **Workloads** — replicas, resource requests and limits, environment variables,
  readiness and a ClusterIP Service.
- **Storage** — a private `/workspace` per Pod, existing PVCs, and read-only
  ConfigMap and Secret mounts.
- **Security** — non-root execution, a read-only root filesystem by default,
  opt-in ServiceAccount tokens, and inline or shared egress settings.

The API is **v1alpha1**. Use trusted images. Sandbox isolation and
[on-demand runs](docs/on-demand-proposal.md) are planned.

## License

[Apache License 2.0](LICENSE)
