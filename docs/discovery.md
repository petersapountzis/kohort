# Discovery and A2A

Opt in to discovery with `spec.discovery`. The controller maintains a
same-name AgentCard in the agent's namespace. Choose one source per agent.

## Publish static skills

Use static metadata for an on-demand worker so a caller can find it before
a Pod exists. Add this fragment to the Agent manifest.

```yaml
spec:
  discovery:
    static:
      description: Review infrastructure changes
      skills:
        - id: review-manifest
          name: Review a Kubernetes manifest
          tags: [kubernetes, review]
```

Define accepted inputs under [Agent parameters](on-demand.md#parameter-binding).
A skill describes a capability. The caller selects the agent by name.

## Discover a running service

For an A2A service, set the following field instead.

```yaml
spec:
  discovery:
    protocol: A2A
```

Kohort fetches `/.well-known/agent-card.json` from the managed ClusterIP.
Allow the controller to reach the Service. Check the resulting metadata
with the [text statistics example](../examples/a2a/agent.yaml).

```sh
kubectl get agents,agentcards
kubectl get agentcard text-stats -o yaml
```

If a refresh fails, the card retains the last known skills and reports
unavailability. A2A clients call the advertised Service directly. The
[gateway](gateway.md) discovers both modes and invokes on-demand agents.
