# Proposal for on-demand execution

**Design only.** The installed CRDs support long-lived HTTP Agents and shared
security profiles. Kohort does not implement `AgentRun`, `executionMode` or
`sandboxProfileRef`. The following sketches describe a possible future API.
For working manifests see the [examples](../examples/README.md).

## Execution model

An `Agent` defines how to run a workload. An `AgentRun` requests one execution
of an on-demand Agent. A CI pipeline, an automation service or a developer
can submit the same resource through the Kubernetes API.

| Mode | Lifetime | Kubernetes resources | How callers interact |
| --- | --- | --- | --- |
| Service | Runs until scaled down or deleted | Deployment and ClusterIP Service | Send requests to a stable DNS name |
| OnDemand | Starts when a run is submitted and exits on completion | Job or sandbox per AgentRun | Submit a task and watch its status |

### Define an on-demand agent

A team can publish a code review runtime once and reuse it across repositories.
The definition sets the image, per-run resources and execution policy.
An idle definition consumes no dedicated Pods.

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: Agent
metadata:
  name: code-reviewer
spec:
  executionMode: OnDemand
  runtime:
    image: registry.example.com/agents/code-reviewer:v1
    resources:
      requests:
        cpu: 500m
        memory: 1Gi
      limits:
        cpu: "2"
        memory: 4Gi
  sandboxProfileRef:
    name: restricted
```

### Submit a task

A pull request workflow can create an `AgentRun` for each revision. Each
run gets its own process, reasoning context and workspace. Concurrent
reviews can modify their checkouts independently.

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: AgentRun
metadata:
  generateName: review-
spec:
  agentRef:
    name: code-reviewer
  task:
    instruction: Review the checkout for breaking API changes and write a report.
  workspace:
    git:
      repository: https://github.com/petersapountzis/kohort.git
      revision: 44f1ac0dd727689fc7f97a9f9fcb4478ac4711ca
    ephemeral:
      size: 2Gi
  timeoutSeconds: 900
```

Kohort resolves the Agent configuration at the start of each run so later
edits apply to future runs. The run controller provisions the workspace,
starts the runtime and tracks completion. Callers watch `AgentRun.status`
for progress, failure reasons and artifact references. The runtime writes
the report to artifact storage before the workspace is reclaimed.

## Architecture

```text
Kubernetes API
  ├── Agent (Service)
  │     ├── Deployment ──► Agent Pods
  │     └── Service ─────► HTTP endpoint
  │
  └── AgentRun ──────────► Agent (OnDemand)
        └── Job or sandbox
              ├── Agent runtime
              └── Per-run workspace
```

The caller decides which tasks to submit and how to use the results.
The operator reconciles Kubernetes resources for each workload. Platform
teams define isolation policies through sandbox profiles, independently
of the agent image.
