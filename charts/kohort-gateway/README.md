# Kohort gateway

Install after the controller. Each release serves one existing workload
namespace. Keep gateway credentials in a separate trusted namespace.
This chart binds the gateway to system:auth-delegator for token and
permission reviews. Its workload Role reads Agents and AgentCards and
creates AgentRuns. It grants no caller permission to invoke Agents.

For an existing workload namespace named engineering, use Helm 3.18+ and kubectl.

```sh
helm upgrade --install reviews oci://ghcr.io/petersapountzis/kohort/charts/kohort-gateway \
  --version 0.1.0-alpha.1 -n kohort-system --set targetNamespace=engineering --wait
kubectl -n kohort-system get secret reviews-gateway -o jsonpath='{.data.ca\.crt}' | base64 -d > ca.crt
kubectl -n engineering create configmap gateway-ca --from-file=ca.crt
```

Use `https://reviews-gateway.kohort-system.svc/mcp` inside the cluster.
Follow the [caller guide](https://github.com/petersapountzis/kohort/blob/main/docs/gateway.md)
to grant invoke on named Agents and mount the projected token and CA.
If direct submission admission checks are enabled, also grant invoke on
those Agents to the reviews-gateway ServiceAccount in kohort-system.

## TLS and upgrades

For local trials Helm creates a 365-day certificate and reuses it on
connected upgrades. Offline rendering generates fresh keys. Keep rendered
Secrets private. For GitOps or production set `tls.existingSecret` to a
separately managed TLS Secret in the release namespace with tls.crt and
tls.key covering the Service DNS name. Distribute its public CA to callers
instead of extracting the generated CA. Plan rotation before expiry.
Restart the Deployment after replacing certificate files.

For a private mirror, set `image.repository` and `image.tag`. Both charts accept the same scheduling and resource settings.
Remove with `helm uninstall reviews -n kohort-system`. Caller grants and
the gateway-ca ConfigMap are managed separately.
