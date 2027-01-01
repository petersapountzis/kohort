# Kohort controller

Install one release per cluster in a dedicated namespace. The chart includes
the four Kohort CRDs, controller permissions, leader election and probes.
It does not install Cilium, Agent Sandbox, admission policies or a gateway.
Use trusted workloads and restrict who can create Agents and AgentRuns.

From the repository root, with Docker, kind, kubectl and Helm 3.18+,
target an existing disposable kind cluster named kohort-kind.

```sh
export KUBECONFIG="$HOME/.kube/kohort-kind"
kubectl config current-context  # expect kind-kohort-kind
docker build -t kohort-controller:dev .
kind load docker-image kohort-controller:dev --name kohort-kind
helm upgrade --install kohort charts/kohort -n kohort-system --create-namespace --wait
kubectl -n kohort-system rollout status deployment/kohort-controller
```

For a registry deployment, push the image first and set `image.repository`
and `image.tag` to its immutable release coordinates. The default image
is for local builds. Use a new tag on each update to roll the Deployment.
Configure `imagePullSecrets`, `resources`, `replicaCount`, `nodeSelector`,
`affinity` and `tolerations` in a values file.

Leave `networkPolicyEnabled` false unless the cluster enforces NetworkPolicy.
Domain filtering also requires Cilium and `ciliumEnabled=true`. See the
[security guide](https://github.com/petersapountzis/kohort/blob/main/docs/security.md).

## Upgrades and removal

Helm installs missing CRDs on first install and leaves existing definitions
alone. Review schema changes and back up resources before upgrading.
Use the same chart version for both steps and include your image overrides.

```sh
helm show crds charts/kohort | kubectl apply --server-side -f -
helm upgrade kohort charts/kohort -n kohort-system --wait
```

Remove gateways and retire managed resources while the controller is still
running. Then run `helm uninstall kohort -n kohort-system`. CRDs remain.
Deleting them would remove all instances cluster-wide.
