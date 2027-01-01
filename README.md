# Kohort

Kohort is a Kubernetes operator for deploying, discovering and invoking
containerized agents. Define an agent once, publish its skills and use
Kubernetes RBAC to control which workloads can invoke it through the gateway.

[Documentation](https://petersapountzis.github.io/kohort/) · [Quickstart](docs/getting-started.md) · [API reference](docs/api.md) · [Gateway](docs/gateway.md) · [Security](docs/security.md) · [Examples](examples/README.md)

## Execution and discovery

An `Agent` defines a container image, execution mode, storage and security
settings. Kohort reconciles the workload and publishes its status through
the Kubernetes API.

| Execution mode | Workload | Discovery |
| --- | --- | --- |
| `Service` | A Deployment behind a ClusterIP Service for persistent HTTP traffic | Static skills or a runtime A2A Agent Card |
| [`OnDemand`](docs/on-demand.md) | A fresh Job for each `AgentRun`, with status tracked through completion | Static skills remain discoverable with zero running Pods |

When discovery is enabled, Kohort publishes a namespaced
[`AgentCard`](docs/api.md#agentcard). For [Agent2Agent (A2A) services](examples/a2a/agent.yaml),
the controller reads `/.well-known/agent-card.json` and refreshes the
advertised skills and interfaces as the service changes.

## Gateway and invocation RBAC

The optional [MCP and HTTP gateway](docs/gateway.md) serves one namespace.
Clients can search by skill, inspect input parameters and invoke on-demand
agents without direct Kubernetes API access. The gateway returns a run ID
for asynchronous execution. A2A clients call Service agents directly at
their advertised endpoints.

The gateway authenticates callers with short-lived ServiceAccount tokens.
It filters discovery results by the caller’s `invoke` permission and checks
that permission again on each request. This Kubernetes Role rule grants
invocation of a single agent named `reviewer`.

```yaml
rules:
  - apiGroups: ["agents.kohort.dev"]
    resources: ["agents"]
    resourceNames: ["reviewer"]
    verbs: ["invoke"]
```

For direct Kubernetes submissions, enable the optional
[admission policy](docs/security.md#require-permission-for-a-specific-agent).
By default, permission to create `AgentRun` resources covers every on-demand
agent in the namespace.

## Security policies and isolation

- **Container policies.** Apply settings per agent or share a
  [`SecurityProfile`](docs/api.md#securityprofile) across a namespace.
  Agents run as non-root with a read-only root filesystem by default.
- **Network egress.** Deny outbound traffic or allow specific CIDRs and TCP
  ports using Kubernetes NetworkPolicy. Domain allowlists with TLS server
  name checks require [Cilium](docs/security.md#egress-enforcement).
- **Workspaces and credentials.** Give each Pod a private workspace or mount
  an existing persistent volume. Mount Secrets and ConfigMaps read-only
  and opt in to ServiceAccount tokens when needed.
- **Sandbox isolation.** The published `v0.1.0-alpha.1` release supports
  [Kubernetes Agent Sandbox](docs/sandboxes.md) for Service replicas.
  Isolation depends on the runtime configured by the cluster administrator.

## Install on Kubernetes

Install one controller per cluster with Helm 3.18+ and permission to install
custom resource definitions and cluster roles.

```sh
helm upgrade --install kohort oci://ghcr.io/petersapountzis/kohort/charts/kohort \
  --version 0.1.0-alpha.1 --namespace kohort-system --create-namespace --wait
```

**[Run your first agent](docs/getting-started.md)** with a public image and
`kubectl`. The quickstart needs no model credentials.

- [Install the optional gateway](charts/kohort-gateway/README.md) for a workload namespace.
- [Configure or upgrade the controller](charts/kohort/README.md) and its custom resources.
- [Verify release images and inspect dependencies](docs/release-security.md).

Kohort is in alpha. The Kubernetes API is `agents.kohort.dev/v1alpha1`.

## License

[Apache License 2.0](LICENSE)
