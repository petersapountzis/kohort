# Kohort controller

Install one release per cluster in a dedicated namespace. The chart includes
the four Kohort CRDs, controller permissions, leader election and probes.
It does not install Cilium, Agent Sandbox, admission policies or a gateway.
Use trusted workloads and restrict who can create Agents and AgentRuns.

Install with Helm 3.18+ and a Kubernetes context with cluster administration permissions.

```sh
chart=oci://ghcr.io/petersapountzis/kohort/charts/kohort
version=0.1.0-alpha.1
helm upgrade --install kohort "$chart" --version "$version" -n kohort-system --create-namespace --wait
kubectl -n kohort-system rollout status deployment/kohort-controller
```

The default image is published for Linux amd64 and arm64. For a private mirror
set `image.repository` and `image.tag`. Configure `imagePullSecrets`, `resources`, `replicaCount`, `nodeSelector`,
`affinity` and `tolerations` in a values file.

Leave `networkPolicyEnabled` false unless the cluster enforces NetworkPolicy.
Domain filtering also requires Cilium and `ciliumEnabled=true`. See the
[security guide](https://github.com/petersapountzis/kohort/blob/main/docs/security.md).

## Upgrades and removal

Helm installs missing CRDs on first install and leaves existing definitions
alone. Review schema changes and back up resources before upgrading.
Use the same chart version for both steps and include your image overrides.

```sh
helm show crds "$chart" --version "$version" | kubectl apply --server-side -f -
helm upgrade kohort "$chart" --version "$version" -n kohort-system --wait
```

Remove gateways and retire managed resources while the controller is still
running. Then run `helm uninstall kohort -n kohort-system`. CRDs remain.
Deleting them would remove all instances cluster-wide.
