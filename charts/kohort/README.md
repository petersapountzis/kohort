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

## Installing from a source checkout

The commands above install the published chart. The checkout chart includes
newer CRDs. It rejects the `0.1.0-alpha.1` controller, which can ignore new
fields, including sandbox settings on AgentRuns. For a fresh install or
upgrade from source, build the controller from the same revision. Point
both image values at that build, even when the checkout still lists the
previous release in `values.yaml`.

Set `REPOSITORY` and `TAG` to that build and check rendering before
installing CRDs. The guard cannot verify custom image contents.

```sh
helm template kohort ./charts/kohort -n kohort-system \
  --set-string image.repository="$REPOSITORY" --set-string image.tag="$TAG" >/dev/null
```

For an existing installation, review the schema changes, back up resources
and apply the **checkout's** CRDs first. Skip this step on a fresh install.

```sh
helm show crds ./charts/kohort | kubectl apply --server-side -f -
```

Use the same build for installation or upgrade. Wait for rollout to finish
before using new fields.

```sh
helm upgrade --install kohort ./charts/kohort -n kohort-system \
  --create-namespace --wait --set-string image.repository="$REPOSITORY" \
  --set-string image.tag="$TAG"
```

## Published chart upgrades and removal

Helm installs missing CRDs on first install and leaves existing definitions
alone. Review schema changes and back up resources before upgrading.
Use the same chart version for both steps and include your image overrides.
Wait for rollout to finish before using new fields. Older controllers can
ignore newer security settings. Avoid downgrading while Agents depend
on those settings.

```sh
helm show crds "$chart" --version "$version" | kubectl apply --server-side -f -
helm upgrade kohort "$chart" --version "$version" -n kohort-system --wait
```

Remove gateways and retire managed resources while the controller is still
running. Then run `helm uninstall kohort -n kohort-system`. CRDs remain.
Deleting them would remove all instances cluster-wide.
