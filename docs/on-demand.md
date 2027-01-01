# Invoke an Agent on demand

An Agent describes the program to run. Its generated AgentCard advertises
the skills and inputs. Each AgentRun supplies values for one invocation.
Kohort creates a Job by default or a fresh [Sandbox](sandboxes.md) when
the Agent specifies a sandbox runtime.

## From a skill to a Job

The [offline reviewer](../examples/ondemand/README.md) checks the size of a
sample pull request. After registering the [Agent](../examples/ondemand/agent.yaml),
find its skill and read the input contract.

```sh
kubectl get agentcards -o custom-columns='AGENT:.spec.agentRef.name,MODE:.status.executionMode,SKILLS:.spec.skills[*].id'
kubectl get agentcard pr-size -o yaml
```

The `check-pr-size` skill belongs to `pr-size`. Submit a new request using
the Agent name from the card. Kubernetes generates a unique name for each run.

```yaml
apiVersion: agents.kohort.dev/v1alpha1
kind: AgentRun
metadata:
  generateName: pr-size-
spec:
  agentRef:
    name: pr-size
  parameters:
    pullRequest: "kohort#42"
```

Kohort sets `PULL_REQUEST=kohort#42` and passes `--max-lines=100`. The
image reads those values and looks up sample statistics locally. A real
reviewer could use its own GitHub credentials to fetch the diff. Kohort
does not fetch the PR or store a task payload in a separate database.

## Parameter binding

Declare `spec.parameters` on the Agent. Use a unique identifier such as
`pullRequest` and a type of `string`, `integer` or `boolean`. Each declaration
must appear in a literal `runtime.env[].value` or `runtime.args[]`.

```yaml
parameters:
  - name: pullRequest
    type: string
    required: true
  - name: maxLines
    type: integer
    default: 100
runtime:
  image: kohort-pr-size:v1
  args: ["--max-lines=${maxLines}"]
  env:
    - name: PULL_REQUEST
      value: "${pullRequest}"
```

A required parameter cannot have a default. Omitted optional parameters
without a default render as an empty string. Values retain their JSON
types through validation. `120` is an integer and `"120"` is a string.
Missing required inputs, unknown names and type mismatches fail the run
before creating a Job or Sandbox.

Kohort substitutes `${name}` once. It preserves argument boundaries and
escapes dollar signs in rendered fields to prevent Kubernetes variable
expansion. Rendered fields are limited to 64 KiB each and 256 KiB combined.
Images, identities, mount paths and Secret references stay under the Agent
author's control. See [run permissions](security.md#run-permissions).

## Execution and cleanup

Kohort allows ten minutes for preparation. For a Job it pins the Agent identity,
generation and egress settings, creates a suspended Job, records its UID
and checks the requested policies before releasing it. The Job has a
separate active deadline, `restartPolicy: Never` and `backoffLimit: 0`.
A lost recorded Job fails the run. Design external side effects to tolerate
duplicate execution.

Sandboxed runs follow the same input and policy checks. Kohort waits for
the upstream controller to confirm suspension before releasing the Sandbox.
Use `status.sandboxName` to inspect the Sandbox and the run UID to select its
Pod. See [on-demand lifecycle](sandboxes.md#on-demand-lifecycle).

Read Job logs via `status.jobName` before the retention period ends. The run
status tracks process completion. The application chooses where to store
durable results. Deleting a run requests workload cleanup immediately. Removing
an Agent from discovery does not cancel its runs.
