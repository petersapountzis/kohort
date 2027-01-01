# Run the Agent image in a Sandbox

Set `spec.sandbox.runtimeClassName` on an Agent to run its image in
[Kubernetes Agent Sandbox](https://agent-sandbox.sigs.k8s.io/docs/getting_started/scope-and-layering/).
The setting is optional and applies to the whole Pod. The application keeps
its existing entrypoint, environment, identity, mounts and network policy.

```yaml
spec:
  sandbox:
    runtimeClassName: kata
```

Replace `kata` with a RuntimeClass that your cluster administrator has
configured and tested. Try the [HTTP and on-demand examples](../examples/sandbox/README.md).

| Execution mode | Default | With `spec.sandbox` |
| --- | --- | --- |
| `Service` | Deployment and ClusterIP Service | One Sandbox per replica, behind the same ClusterIP Service |
| `OnDemand` | One Job per AgentRun | One fresh Sandbox per AgentRun |

Kohort builds the [Sandbox Pod template](https://agent-sandbox.sigs.k8s.io/docs/api/)
from the Agent. The upstream controller creates and manages the Pod. Kubernetes
selects the runtime. Your application decides how to handle requests and
communicate with other Agents.

## Cluster setup

1. Configure the runtime on eligible nodes and create its
   [RuntimeClass](https://kubernetes.io/docs/concepts/containers/runtime-class/).
   Verify the handler and node scheduling with your platform team. A class that
   points to `runc` provides ordinary container isolation. The class name alone
   cannot prove that a VM or a userspace kernel is in use.
2. Install the [core Agent Sandbox controller and CRD](https://agent-sandbox.sigs.k8s.io/docs/getting_started/install_prerequisites/).
   Kohort uses `agents.x-k8s.io/v1beta1`, tested with
   [v1.0.15](https://github.com/kubernetes-sigs/agent-sandbox/releases/tag/v1.0.15).
   Review its cluster-wide permissions before installing the release. This
   integration needs only the core controller and CRD.

   ```sh
   kubectl apply --server-side -f https://github.com/kubernetes-sigs/agent-sandbox/releases/download/v1.0.15/sandbox.yaml
   kubectl -n agent-sandbox-system rollout status deployment/agent-sandbox-controller
   ```
3. Install the matching Kohort controller, RBAC and CRDs. Kohort discovers the
   Sandbox API at startup. Restart the manager if you installed Agent Sandbox
   after Kohort. Other Agents can run without this dependency.

```sh
kubectl get runtimeclass
kubectl api-resources --api-group=agents.x-k8s.io
kubectl explain agent.spec.sandbox
kubectl explain agentrun.status.sandboxName
```

**Kohort `v0.1.0-alpha.1` supports sandboxed Services only.** Sandboxed
AgentRuns require the [OnDemand integration](https://github.com/petersapountzis/kohort/commit/11d9a38).
Keep the controller image, RBAC and CRDs on the same revision. If installing
from a source checkout, override the chart's `image.repository` and `image.tag`
with an image built from that checkout. Wait for the updated controller
before submitting sandboxed workloads. An older controller paired with a
newer CRD could launch an ordinary Job for a sandboxed AgentRun.

## Service lifecycle

Requests to one replica share its process and files. A request does not create
a Sandbox. Use OnDemand for a fresh environment for each invocation.

Kohort watches the Sandbox `Ready` condition for the current generation.
Scaling to zero suspends the Sandboxes, removes their Pods and preserves the
Service. Resuming creates new Pods. Scaling down to a positive count removes
surplus replicas.

Pod template edits, including a change of image or mounts, take effect when
the upstream controller creates a Pod. Kohort therefore replaces affected
Sandboxes when the template changes. Switching between a Deployment and
Sandboxes drains the previous workload before creating its replacement.
Plan for an interruption during these changes. The Service address stays
stable.

## On-demand lifecycle

The registered Agent has no running Pod. Submit the same
[AgentRun](on-demand.md) you would use with a Job. The caller cannot select
a different runtime. Kohort renders the parameters, pins the template and
records the Sandbox UID. It waits for confirmed suspension and verifies the
requested egress policies before releasing the workload.

The Pod uses `restartPolicy: Never`. The Sandbox retains a failed Pod and
reports the outcome through its `Finished` condition. Read `status.phase` on
the AgentRun. A successful Pod has stopped, so its Sandbox can show
`Ready=False` with reason `PodSucceeded`.

The timeout starts at release and includes scheduling time. Kohort also
sets an absolute Sandbox shutdown time. After completion, Kohort keeps the
Sandbox and its logs for the configured retention window. It adds a
[scheduling gate](https://kubernetes.io/docs/concepts/scheduling-eviction/pod-scheduling-readiness/)
to the template to block execution of replacement Pods during retention.
Deleting an AgentRun requests immediate cleanup. Keep external side effects
idempotent. A lost Pod during active execution can be replaced upstream.

## Workspace

The Agent sees `/workspace` directly. The default scratch directory belongs
to the Pod. Its contents disappear when the Pod is removed. To reuse files,
mount a writable claim that already exists in the same namespace.

```yaml
spec:
  workspace:
    enabled: false
  persistentMounts:
    - claimName: projects
      mountPath: /workspace
```

Kohort does not provision or delete the claim. Check the runtime's storage
support, filesystem permissions and volume access modes. A new Sandbox that
mounts the same claim can see old data. Use separate claims for data that
must stay separate. The same principle applies to [credentials](security.md)
that the Agent is allowed to read.

## Troubleshooting

- **Missing API or class.** Check the Agent's `Ready` condition and message.
  Kohort blocks new work and keeps the requested runtime mandatory.
  The controller watches referenced RuntimeClasses and rechecks affected
  Agents when a class is restored.
- **Sandbox is pending.** Inspect the Sandbox conditions, Pod events,
  node runtime configuration and PVC binding. If a run reports
  `SandboxPending`, check that the upstream controller is running.
- **Run finished.** Find its Sandbox in `status.sandboxName` and read logs
  using the run UID as shown in the [example](../examples/sandbox/README.md#on-demand-worker).
  The AgentRun record remains after child cleanup.
