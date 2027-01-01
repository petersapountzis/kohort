# Kohort

**Run agents on Kubernetes and let them find and call each other.**

Bring a container image built with your preferred language or framework.
Kohort can keep it running as an HTTP service or start a fresh Kubernetes
Job for each request. You decide who can call it and what it can access.

[Quickstart](docs/getting-started.md) · [Examples](examples/README.md) · [API reference](docs/api.md) · [Releases](https://github.com/petersapountzis/kohort/releases)

## How it works

Imagine a coding assistant that needs to check the size of a pull request.
Your team already has a script for that. Package it in a container and
register it with Kohort as an on-demand agent.

1. **Find a reviewer.** The assistant searches for the `check-pr-size` skill
   through the optional MCP gateway. The reviewer is discoverable even
   when it has no running Pods.
2. **Ask for a check.** The assistant supplies a pull request ID. The gateway
   checks its permissions and validates the inputs. The assistant needs
   no direct access to the Kubernetes API.
3. **Run once.** Kohort starts a Job and tracks it to completion. The gateway
   returns a run ID. Use `kubectl` to check the outcome and read the logs.

The reviewer can be a simple script. It needs neither a language model
nor its own MCP server. [Try the two-agent example](examples/gateway/README.md).

## What you control

| You choose | Kohort handles |
| --- | --- |
| How an agent runs | Keep an HTTP service available or launch a separate [on-demand run](docs/on-demand.md) for each request. |
| How callers find it | Publish skills and accepted inputs in a catalog. Callers can search through [MCP or HTTP](docs/gateway.md) and invoke on-demand agents. |
| Who can use it | Grant a caller permission to invoke specific agents through the gateway using Kubernetes roles. |
| What it can access | Mount secrets and workspaces, share [security policies](docs/security.md) and restrict outbound traffic on supported clusters. |

Agents run as non-root by default. Use trusted images. For additional isolation,
the published alpha supports [sandboxed HTTP services](docs/sandboxes.md)
on clusters with Kubernetes Agent Sandbox and a suitable runtime.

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
