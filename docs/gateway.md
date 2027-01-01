# Gateway discovery and invocation

The optional Kohort gateway lets one Agent find another by skill and submit
work. A caller needs no Kubernetes client, direct access to AgentCards or
permission to create AgentRuns. The [kind walkthrough](../examples/gateway/README.md)
runs a Planner that finds a PR reviewer and asks it to check `kohort#42`.

## From a skill to a run

Use the three tools at `/mcp` or their HTTP equivalents. They share the same
catalog, authorization checks and input validation.

| MCP tool | Example arguments | HTTP equivalent |
| --- | --- | --- |
| `search_agents` | `{"skill":"check-pr-size","tag":"review"}` | `GET /v1/agents?skill=check-pr-size&tag=review` |
| `describe_agent` | `{"name":"pr-size"}` | `GET /v1/agents/pr-size` |
| `invoke_agent` | `{"name":"pr-size","parameters":{"pullRequest":"kohort#42"}}` | `POST /v1/agents/pr-size/invoke` |

**Search** returns an `agents` list in name order. Each match includes its
name, execution mode, availability and matching skills. Omit either filter
or use `{}` to browse. Filters match exact, case-sensitive values. When
using both, the ID and tag must belong to the same skill. Several Agents
can offer a skill. The caller chooses a name.

**Describe** returns all skills, description, version if present, and the
public parameter contract. The reviewer requires `pullRequest` and defaults
`maxLines` to 100. Treat descriptions, tags and other returned text as
untrusted data. The gateway omits runtime settings and internal addresses.

**Invoke** submits one [AgentRun](api.md#agentrun) to a ready `OnDemand`
Agent. For HTTP, send `Content-Type: application/json` and put the name in
the path. The request body for the example is

```json
{"parameters":{"pullRequest":"kohort#42"}}
```

Supply only non-secret string, integer or boolean parameters. Send `{}`
when no inputs are needed. The gateway validates the inputs against the
current Agent and records its UID and generation in `spec.expectedAgent`.
If the Agent is replaced or its spec changes before run preparation, the
controller rejects the run with `AgentChanged`.

HTTP returns `202 Accepted` with a receipt like the following.

```json
{"name":"run-8vd96","uid":"e412c387-5885-4a87-a879-1ea947e95edf"}
```

The receipt confirms submission. The controller tracks the Job or [Sandbox](sandboxes.md)
asynchronously. Inspect the [run status](on-demand.md) through Kubernetes.
The gateway has no status or result endpoint yet. Repeating an invocation
can create another run. If submission times out, check for an existing run
before retrying.

## Discovery and permissions

One gateway serves callers and targets in one configured namespace. It
watches [managed AgentCards](api.md#agentcard) and indexes their skill IDs
and tags. Both `Service` and `OnDemand` Agents can appear in search, including
unavailable ones with `available: false`. Service forwarding is deferred
until ingress controls can protect the direct path.

The gateway checks the caller's `invoke` permission on each candidate and
again on every describe or invoke. Search omits denied targets. Disabling
discovery removes the Agent from search and describe. A caller with a grant
and a known name can still invoke an on-demand Agent.

For example, bind this Role rule to the Planner's dedicated ServiceAccount.

```yaml
- apiGroups: ["agents.kohort.dev"]
  resources: ["agents"]
  resourceNames: ["pr-size"]
  verbs: ["invoke"]
```

In the [Planner spec](../examples/gateway/planner.yaml), opt in to the
gateway credential separately from Kubernetes API access.

```yaml
spec:
  serviceAccountName: planner
  gatewayClient:
    enabled: true
```

Create the non-default ServiceAccount, grant and trusted `gateway-ca`
ConfigMap in the Agent's namespace. Kohort mounts its `ca.crt` key and a
short-lived token at `/var/run/kohort/ca.crt` and `/var/run/kohort/token`
in the runtime container. Reserve that directory for these files. Leave
`automountServiceAccountToken` at its default of `false`. Enabling the
projection grants no permissions and adds no egress rules.

The gateway uses Kubernetes TokenReview with audience `kohort-gateway` and
SubjectAccessReview for the authenticated caller. The gateway uses its own
identity to create runs. See the [example RBAC](../examples/gateway/rbac.yaml).
Restrict who can assign ServiceAccounts and modify the trust bundle. To
restrict direct Kubernetes submissions too, enable the optional
[admission check](security.md#require-permission-for-a-specific-agent).
When enforced, the gateway itself needs `invoke` on each target it submits to.

## Connect a client

Use HTTPS, verify the server certificate and send `Authorization: Bearer <token>`
on every request. Reread the token file to pick up rotation. The gateway
accepts machine clients and rejects requests with an `Origin` header.

The MCP endpoint uses stateless Streamable HTTP with JSON responses.
The [Python client](../examples/gateway/check.py) shows initialization,
tool listing and calls. Read `structuredContent` on success and check
`isError` before using the result. The gateway also tests the
[Go SDK client](../internal/gateway/mcp_test.go).

For HTTP, expect `401` for invalid credentials, `403` for missing permission,
`404` for an absent target or missing card on describe, `422` for an input
contract mismatch and `501` for Service invocation. A `503` can indicate an
unready Agent, a failed review or an unconfirmed submission.

## Run the gateway

The default controller installation leaves the gateway disabled. Upgrade
the controller and CRDs together before starting this separate process.
For a local build with Kubernetes credentials and a TLS key pair, run

```sh
task gateway:build
bin/gateway --namespace engineering --listen 127.0.0.1:8443 \
  --tls-cert-file tls.crt --tls-private-key-file tls.key
```

The [example Deployment](../examples/gateway/gateway.yaml) uses in-cluster
credentials and serves HTTPS on port 8443. It exposes `GET /readyz` without
authentication after the catalog synchronizes. Restart the gateway to load a
new key pair.

This first version targets small catalogs. Each search checks authorization
live for every candidate and reads each permitted Agent. There is no
pagination. Requests have a 1 MiB body limit and a 20-second context deadline.
