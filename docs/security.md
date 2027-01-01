# Security and networking

Use trusted workload images. A SecurityProfile controls container settings
and egress. To run the Agent image in a [Kubernetes Agent Sandbox](sandboxes.md),
select a verified RuntimeClass on the Agent. Cluster administrators configure
the isolation runtime. Restrict available classes with admission policy if a
specific isolation level is required. A sandboxed process can still access
its mounted credentials and files.

## Container defaults

Kohort sets `runAsNonRoot: true` and `RuntimeDefault` seccomp on the Pod.
The agent container drops all Linux capabilities, disallows privilege escalation
and uses a read-only root filesystem by default. Choose an image with a numeric
non-root user or set `runAsUser`. Use `/workspace` for scratch files.
See the [API reference](api.md#storage) for persistent and projected mounts.

## Kubernetes API access

Set `spec.serviceAccountName` to run the workload under an existing ServiceAccount
in the Agent's namespace. If omitted or cleared, Kohort selects the
namespace's `default` account. A missing account prevents Pod creation.
Kohort does not create ServiceAccounts or RBAC bindings.

Automatic token mounting is disabled by default. For a workload that calls the
Kubernetes API, select a least-privileged account and opt in explicitly.

```yaml
spec:
  serviceAccountName: diagnostics-agent
  automountServiceAccountToken: true
  runtime:
    image: diagnostics-agent:v1
```

Kohort sets the flag on the Pod template, overriding the ServiceAccount's
automount setting. Clearing the flag restores `false`. Kubernetes handles
token projection and rotation. The account's existing permissions still apply.

For [gateway clients](gateway.md#discovery-and-permissions), leave automatic
token mounting disabled. The gateway uses a separate token with the
`kohort-gateway` audience.

## Restrict credentials on Agents

An Agent author can choose a Secret or ServiceAccount in the workload namespace
by default. To restrict that choice, install the optional
[credential policy and binding](../config/admission/agent-credentials.yaml)
from this checkout. With default API server settings, the CEL list operations
require Kubernetes 1.35 or later. The policy ships separately from the charts.

For each Agent creation or update in a protected namespace, the API server
checks the **author's** custom `use` permission on the following names.

- The selected ServiceAccount, including `default` when omitted or cleared.
  This applies even with token automount disabled.
- Every Secret in `runtime.env[].valueFrom.secretKeyRef`, `envFrom`,
  `files` and `files[].sources`, including optional references.

An image-only edit rechecks all credentials. The policy skips the status
subresource. It supports up to 26 distinct Secrets per Agent to stay within
the [CEL authorization budget](https://kubernetes.io/docs/reference/using-api/cel/#resource-constraints).
Repeated names count once toward that limit. Very large lists of repeated
references can still exhaust the evaluation budget. In both cases the API
server rejects the write.

### Grant an author access

An administrator can bind this Role to the identity deploying the Agent in
`engineering`. Grant permission to write Agents separately. This example
lets an author select the `reviewer` ServiceAccount and reference only
`reviewer-github` through this Role.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: use-reviewer-credentials
  namespace: engineering
rules:
  - apiGroups: [""]
    resources: ["serviceaccounts"]
    resourceNames: ["reviewer"]
    verbs: ["use"]
  - apiGroups: [""]
    resources: ["secrets"]
    resourceNames: ["reviewer-github"]
    verbs: ["use"]
```

Save the Role as `reviewer-use.yaml`. For an existing deployment
ServiceAccount named `editor`, run the following from the repository root.

```sh
kubectl apply -f reviewer-use.yaml
kubectl -n engineering create rolebinding reviewer-use \
  --role=use-reviewer-credentials --serviceaccount=engineering:editor
kubectl apply -f config/admission/agent-credentials.yaml && \
  kubectl label namespace engineering agents.kohort.dev/credential-policy=enforced
```

Try this in a test namespace first. Wait for the policy and RBAC caches to
converge. As the author, use `kubectl create --dry-run=server` to verify an
allowed Agent succeeds and an unauthorized Secret returns a `Missing use
permission` denial from this policy. Restrict writes to namespace
labels, admission policies and bindings. Removing the namespace label
turns off this check.

### Understand the boundary

The custom `use` verb grants no direct Secret reads or writes. The controller
and gateway need no Secret API access for this feature. Treat `use` plus
Agent write access as sensitive as reading the credential because authors
control the code that consumes it.

Secret files are read-only. [Select only the keys the workload needs](api.md#configuration-files).
Authorization applies to the entire Secret. Store keys that require different
permissions in separate Secrets. Give the token itself only the permissions the
workload needs. A read-only file can contain a token with write access.

Review existing Agents before opting in. Revoking a grant affects future
Agent writes. Existing Agents can still run with their credentials. Restrict
[other ways to create workloads](https://kubernetes.io/docs/concepts/security/rbac-good-practices/#workload-creation)
and broad RBAC grants separately. An invocation-only caller needs no `use`
grant. Control invocation with the rules below.

## Run permissions

By default, permission to create AgentRuns lets a caller invoke any OnDemand Agent in
that namespace, including its configured ServiceAccount, mounts and credentials.
Use namespace boundaries or admission controls to limit access. Keep write
access to Jobs, Sandboxes, Pods, policies, Agents and AgentCards restricted. The supplied
AgentCard roles are read-only. Cluster administrators can still write cards.

Treat parameters and defaults as public to readers of the corresponding
resources. Values can also appear in Pod arguments and logs. Use Secret
references or projected files for credentials. Avoid inserting caller inputs
into shell scripts or code. Validate application-level values, especially
flags, paths and repository identifiers, in the image.

Each run has its own policy selector based on the run UID. Policies use
the egress configuration captured at preparation time. Changing a profile
affects future runs. Cancel active runs separately if their access must
change. Policy verification checks Kubernetes objects and cannot attest
to enforcement by the network plugin.

### Require permission for a specific Agent

By default, permission to create AgentRuns covers every OnDemand Agent in
the namespace. To restrict direct submissions, install the optional
[admission policy and binding](../config/admission/agentrun-invoke.yaml)
on a cluster supporting `admissionregistration.k8s.io/v1` ValidatingAdmissionPolicy.
This is separate from the default manager installation.

First grant the submitter `create` on `agentruns` and the custom verb `invoke`
on the intended Agent names. A Role can express the latter with this rule.

```yaml
- apiGroups: ["agents.kohort.dev"]
  resources: ["agents"]
  resourceNames: ["reviewer"]
  verbs: ["invoke"]
```

Review existing submitters and wildcard grants before enabling enforcement.
The API server checks `spec.agentRef.name` at creation. The run spec is
immutable. Controller status updates and existing runs are unaffected.

```sh
kubectl apply -f config/admission/agentrun-invoke.yaml
kubectl label namespace engineering agents.kohort.dev/invocation-policy=enforced
```

Restrict writes to namespace labels and the policy. Test with the actual
submitter after RBAC and admission caches have synchronized. A server-side
dry run against a disallowed Agent must fail. To disable this check for the
namespace, remove the `agents.kohort.dev/invocation-policy` label.

## Reusable security profiles

A namespaced `SecurityProfile` stores the same settings as `Agent.spec.security`.
For example, several Agents can share a read-only root filesystem and deny outbound
connections with one profile.

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: SecurityProfile
metadata:
  name: offline
spec:
  readOnlyRootFilesystem: true
  egress:
    mode: DenyAll
---
apiVersion: agents.kohort.dev/v1alpha1
kind: Agent
metadata:
  name: offline-echo
spec:
  runtime:
    image: kohort-echo:v2
  securityProfileRef:
    name: offline
```

Choose either `securityProfileRef` or inline `security`. Omitting both retains
the usual Agent defaults. The reference resolves only in the Agent's namespace.
Service accounts and API credential settings stay on the Agent.

Editing a profile requeues every Agent referencing it. A missing, deleting or
unreadable profile blocks startup and scales the Deployment to zero or
removes the affected Service Sandboxes. Check the Agent's Ready condition for `SecurityProfileUnavailable`.
Restoring the profile allows reconciliation to resume.

Restrict profile write access to trusted users. Profiles are optional, so a
cluster that requires specific profiles must also enforce that choice at admission.
Install the profile CRD and updated manager RBAC before rolling out the controller.
Wait for the new controller to be active before submitting references.

## Egress enforcement

| Agent configuration | Resources managed by Kohort | Manager flags |
| --- | --- | --- |
| Omitted or `AllowAll` | No Kohort egress policy | None |
| `DenyAll` | An egress NetworkPolicy with no allowed destinations, including DNS | `--network-policy-enabled` |
| `AllowList` with CIDRs | NetworkPolicy with one TCP port per destination | `--network-policy-enabled` |
| `AllowList` with domains or mixed rules | NetworkPolicy for isolation and CIDRs, plus CiliumNetworkPolicy for DNS and domains | `--network-policy-enabled --cilium-enabled` |

Both flags default to false. Enable them only after verifying support in the
cluster. The flags do not install a network plugin. These rules cover outbound
traffic from the entire Pod. They do not restrict inbound connections.

[Kubernetes NetworkPolicies](https://kubernetes.io/docs/concepts/services-networking/network-policies/)
are additive. Another policy selecting the same Pod can grant additional access.
`AllowAll` leaves existing cluster policies in effect. Review overlapping rules
and test traffic on your cluster.

Kohort reconciles egress before starting Service workloads or releasing
AgentRuns. For restricted Agents, missing support or policy reconciliation
errors block startup. Kohort scales an existing Deployment to zero or removes
the affected Service Sandboxes. Check the Ready condition for `EgressBlocked`.
Scale-down takes time. The controller can verify policy objects, but it cannot
prove that the network plugin has applied them.

## Domain egress

On a Cilium cluster with DNS policy enforcement, the L7 proxy and policy validation
enabled, start the manager with `--network-policy-enabled --cilium-enabled`.
Kohort checks for the Cilium API at startup. The DNS rule assumes cluster DNS
Pods labeled `k8s-app: kube-dns` in `kube-system`.

```yaml
spec:
  security:
    egress:
      mode: AllowList
      allow:
        - domain: api.example.com
          port: 443
        - domain: legacy.example.com
          port: 8080
          tls: false
```

By default, each domain rule requires a TLS handshake with the matching server
name (SNI) on any TCP port. This also applies to existing rules when the controller
upgrades. Set `tls: false` for plaintext TCP or clients that omit SNI. This removes
the handshake check and retains DNS-based address and port filtering. CIDR rules
do not accept `tls`. SNI is supplied by the client. Applications still need to
verify certificates, and this policy does not inspect encrypted HTTP headers.

Kohort watches Cilium policies when the API is present at manager startup.
Restart the manager after adding the Cilium CRD. Kohort waits for Cilium to
report `Valid=True`. A domain policy change replaces the policy and can
interrupt the workload while the replacement is validated.

[Cilium DNS rules](https://docs.cilium.io/en/stable/security/dns/) allow lookups
for the listed names. Different domains can share an IP address, so Kohort also
sets [TLS server names](https://docs.cilium.io/en/stable/security/policy/layer4/#limit-tls-server-name-indication-sni)
on each domain rule unless explicitly disabled.
Try the [domain egress example](../examples/README.md#domain-egress).
