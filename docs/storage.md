# Workspaces and storage

A Pod gets a private scratch directory at `/workspace` by default.
Its contents survive a container restart and disappear with the Pod.
Keep this default for disposable work and put durable outputs elsewhere.

## Reuse an existing volume

Create a PersistentVolumeClaim in the agent's namespace first. Disable
the scratch volume when mounting the claim at the same path.

```yaml
spec:
  workspace:
    enabled: false
  persistentMounts:
    - claimName: project-data
      mountPath: /workspace
```

Kohort leaves the claim in place after the run. All replicas and concurrent
runs reference the same claim. Check the volume's access modes and decide
how writers coordinate before sharing a workspace.

## Supply configuration

Use [read-only file mounts](api.md#configuration-files) for ConfigMaps
and Secrets. Select individual keys with `items` on a compatible controller
and CRD. Omit it only when the Agent should see all keys. Keep credentials
out of run parameters. Code in the container can read its mounted files.
[Restrict which credentials Agent authors can use](security.md#restrict-credentials-on-agents).
