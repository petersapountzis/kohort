# Identity and invocation RBAC

Use a separate ServiceAccount for each caller that needs different access.
The [gateway](install-gateway.md) authenticates a projected token and asks
Kubernetes whether that identity may invoke a named agent.

## Grant access to one agent

This example assumes an existing `engineering` namespace, a caller named
`planner` and an on-demand agent named `reviewer`.

```sh
kubectl -n engineering create role invoke-reviewer \
  --verb=invoke --resource=agents.agents.kohort.dev --resource-name=reviewer
kubectl -n engineering create rolebinding planner-reviewer \
  --role=invoke-reviewer --serviceaccount=engineering:planner
```

As an administrator with impersonation permission, verify the grant.

```sh
kubectl -n engineering auth can-i invoke agents/reviewer \
  --as=system:serviceaccount:engineering:planner
```

Expect `yes`. Test a second name that the caller should be denied.
Kubernetes may warn that `invoke` is a custom verb.

## Keep access paths separate

- **Agent authors** choose the workload identity and credentials. Opt into
  the [credential policy](security.md#restrict-credentials-on-agents) to
  check `use` permission on each selected ServiceAccount and Secret.
- **Gateway clients** need the [projected credential and CA](gateway.md#discovery-and-permissions).
  The gateway creates runs using its own identity.
- **Direct AgentRun creators** can submit work to all on-demand agents in a
  namespace by default. Enable the [admission policy](security.md#require-permission-for-a-specific-agent)
  to check per-agent access on that path too.
- **Service callers** connect directly. Use application authentication and
  cluster network controls to protect those endpoints.
