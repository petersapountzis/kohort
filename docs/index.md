# Kohort

**Deploy, discover and invoke containerized agents on Kubernetes.**

Kohort manages the workload, publishes its skills and checks who can invoke
it through the gateway. Your container supplies the agent logic.

[Install Kohort](install.md){ .md-button .md-button--primary }
[Explore the architecture](architecture.md){ .md-button }

!!! info "Development documentation"
    These pages follow `main`. For the API and guides shipped with a specific release,
    choose a [documentation version](versions/index.md).

## Choose a starting point

<div class="grid cards" markdown>

-   :material-rocket-launch-outline: **Run a container on demand**

    ---

    Submit a Job and inspect its output using a public image and kubectl.

    [Run your first agent →](getting-started.md)

-   :material-radar: **Publish agent capabilities**

    ---

    Register static skills or discover them from a running A2A service.

    [Configure discovery →](discovery.md)

-   :material-key-outline: **Delegate invocation**

    ---

    Give a caller access to a named agent through MCP or HTTP.

    [Configure invocation RBAC →](access.md)

-   :material-shield-check-outline: **Restrict workloads**

    ---

    Share container defaults and limit outbound network access.

    [Define security policies →](security.md)

</div>
