# Architecture and execution

Kohort runs a cluster-wide controller. Teams define agents within namespaces
using four [Kubernetes resources](api.md). The controller watches those
resources and reconciles the workloads they describe.

```mermaid
flowchart LR
    A[Agent] --> C[Kohort controller]
    P[SecurityProfile] --> C
    R[AgentRun] --> C
    C --> D[Deployment + Service]
    C --> J[Job per run]
    C --> K[AgentCard]
    K --> G[MCP / HTTP gateway]
    G -->|Authorized submission| R
```

## Choose an execution mode

| | Service | OnDemand |
| --- | --- | --- |
| Best fit | Requests that need a warm HTTP endpoint | Independent tasks that finish |
| Default workload | Deployment and ClusterIP Service | One Job per AgentRun |
| Discovery | Static or runtime A2A card | Static card, available before execution |
| Caller | Connect directly to the Service | Submit an AgentRun or use the gateway |
| Inspect | `kubectl get agents` | `kubectl get agentruns` |

An idle on-demand agent has no worker Pod. Each request pays the startup
cost of scheduling and starting a new workload. Choose a Service when
preserving a running process matters more than eliminating idle replicas.

## Follow a request

```mermaid
sequenceDiagram
    participant Client
    participant Gateway
    participant API as Kubernetes API
    participant Controller
    Client->>Gateway: Search for a skill
    Gateway->>API: Check caller identity and invoke permissions
    Gateway-->>Client: Authorized matches
    Client->>Gateway: Invoke a named agent
    Gateway->>API: Recheck access and create AgentRun
    API-->>Gateway: Run name and UID
    Gateway-->>Client: Submission receipt
    API-->>Controller: AgentRun event
    Controller->>API: Create Job and track completion
```

A receipt confirms submission. Inspect the run and Job logs through
Kubernetes for the outcome. See [gateway behavior](gateway.md) for retries
and [on-demand execution](on-demand.md) for cleanup.
