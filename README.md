# Kohort

A Kubernetes operator for deploying agents. The first lab explores how Kubernetes
stores a new resource before a controller knows how to run it.

## M0 · Register an Agent

Use Go 1.26+, Task, make, Docker, kind and kubectl. This checkout uses
Kubebuilder 4.16.0 and kind 0.33.0. The Taskfile looks in bin/ first.
The lab has a dedicated kubeconfig at ~/.kube/kohort-kind.

```sh
task cluster:up
task lab
task inspect
```

The sample requests two replicas. The image uses a reserved placeholder domain.
No image pull, model key or running manager is needed for this lab.

## Follow one field

1. Find Replicas in [AgentSpec](api/v1alpha1/agent_types.go). Why a pointer?
   We need to distinguish an omitted count from an explicit zero.
2. Find replicas in the [generated CRD](config/crd/bases/agents.kohort.dev_agents.yaml).
   The Go markers become rules that the API server applies. Edit the Go source
   and run `task lab` to regenerate and install the schema.
3. Predict what happens if you remove the field, then try zero and minus one.
   Run these from the repository root. Server-side dry runs leave echo unchanged.

```sh
(
  export KUBECONFIG="$HOME/.kube/kohort-kind"
  for count in null 0 -1; do
    bin/kubectl -n default patch agent echo --type=merge --dry-run=server \
      -p "{\"spec\":{\"replicas\":$count}}" -o jsonpath="{.spec.replicas}"
    echo
  done
)
```

The API server defaults the missing count to one, accepts zero and rejects
negative counts. Run `task inspect` again. The stored value should still be two.

## Where does a Pod come from?

Read [Reconcile](internal/controller/agent_controller.go). It returns immediately.
Even starting this manager would leave echo without a Deployment. Our next
exercise is to decide what the reconciler should do when the Deployment is
missing, already correct, or owned by somebody else. Once we have a working
controller, we can replace the placeholder with a deterministic Python agent
managed with uv and explore A2A discovery.

## Development

- `task build` regenerates code and manifests, runs vet and builds bin/manager.
- `task test` runs the Go suite with envtest, which downloads local test binaries.
- `task cluster:down` deletes the lab cluster after confirmation.

- `task k9s` opens the lab in K9s. Enter `:agents` and select echo with `y` to inspect its YAML.
