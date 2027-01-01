# Kohort

Kohort is a declarative Kubernetes control plane for agentic workloads.
Deploy a kohort of agents from your own container images. Keep an HTTP
service running or start a fresh workload for each request. Publish skills
for discovery and share security policies across agents.

[Helm controller](charts/kohort/README.md) · [Helm gateway](charts/kohort-gateway/README.md) · [Quickstart](docs/getting-started.md) · [API reference](docs/api.md) · [Gateway and MCP](docs/gateway.md) · [Security and networking](docs/security.md) · [Examples](examples/README.md)

## Install on Kubernetes

Use Helm 3.18+ with a Kubernetes context that can install CRDs and cluster RBAC.
Install one controller per cluster.

```sh
helm upgrade --install kohort oci://ghcr.io/petersapountzis/kohort/charts/kohort \
  --version 0.1.0-alpha.1 --namespace kohort-system --create-namespace --wait
```

[Run your first Agent](docs/getting-started.md) or
[add a gateway](charts/kohort-gateway/README.md) for a workload namespace.
Review the [CRD upgrade steps](charts/kohort/README.md#upgrades-and-removal)
before changing versions.

## The API

Kohort provides four namespaced resources in `agents.kohort.dev/v1alpha1`.

| Resource | Purpose |
| --- | --- |
| [Agent](docs/api.md#agent) | Define the image, execution mode, runtime settings and optional discovery. |
| [AgentCard](docs/api.md#agentcard) | Discover an Agent's skills, parameters and available interfaces. Kohort publishes the card. |
| [AgentRun](docs/api.md#agentrun) | Invoke an on-demand Agent once and track its outcome. |
| [SecurityProfile](docs/api.md#securityprofile) | Share container and egress settings across Agents. |

The [quickstart](docs/getting-started.md) runs a container on demand and
reads its output. For agent-to-agent delegation, see the [MCP gateway](docs/gateway.md).

## What Kohort manages

- **Workloads** — Deployments and ClusterIP Services for HTTP agents, or a
  separate Job for each on-demand run.
- **[Sandboxes](docs/sandboxes.md)** — run your own image in a Kubernetes
  Agent Sandbox per Service replica or on-demand invocation.
- **Storage** — a private `/workspace` per Pod, existing PVCs, and read-only
  ConfigMap and Secret mounts.
- **Security** — non-root execution, a read-only root filesystem by default,
  opt-in ServiceAccount tokens, and inline or shared egress settings.

The API is **v1alpha1**. Use trusted images. Sandbox isolation depends on
the runtime configured by the cluster administrator.

## License

[Apache License 2.0](LICENSE)
