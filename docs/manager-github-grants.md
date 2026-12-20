# Manager GitHub grants

Each manager can fetch the caller's GitHub App user grant from muster's RFC 8693 broker when a commit or private skill needs it. Ordinary reads require no GitHub grant. Each manager has its own provider App name, grant target and confidential broker client; its client may exchange for that target only.

| Input | Manager minimum | GitHub App issuer | OAuth client Secret |
| --- | --- | --- | --- |
| `agentManager.github.tokenExchange.enabled` | `3.0.0-rc.10` | `https://github.com/apps/giantswarm-agent-manager` | `giantswarm-agent-manager-oauth-client` |
| `clusterManager.github.tokenExchange.enabled` | `0.37.0-rc.1` | `https://github.com/apps/giantswarm-cluster-manager` | `giantswarm-cluster-manager-oauth-client` |
| `modelManager.github.oauth.tokenExchange.enabled` | `1.20.0-rc.10` | `https://github.com/apps/giantswarm-model-manager` | `giantswarm-model-manager-oauth-client` |
| `skillManager.github.oauth.tokenExchange.enabled` | `0.2.0-rc.1` | `https://github.com/apps/giantswarm-agent-skills` | `giantswarm-skill-manager-oauth-client` |

The cluster- and skill-manager inputs require an explicit `versions.components.<manager>` hold at or above the listed minimum. This selects an exchange-capable release over the meta chart's defaults. The model-manager input takes such a hold too, and a hold decides alone. Without a `versions.components.model-manager` hold, the meta chart's own model-manager range applies: from the meta chart `4.185.0-rc.1` on (giantswarm/agent-platform#1455, release `4.185.0`) it starts at `1.22.0-rc.1` or later (`2.0.0` today), above the minimum, so the input needs no hold there. A `versions.chart` hold below `4.185.0-rc.1` without the model-manager hold is refused: hold the model-manager at the minimum or later, or the meta chart at `4.185.0-rc.1` or later. muster must be at least `5.63.2`; the meta chart must be at least `4.181.0-rc.3`, which includes the grant-broker connectivity changes in giantswarm/agent-platform#1375.

GPM generates `<manager>-github-broker` in `agent-platform`, with `client-id` and `client-secret`. Both the manager and muster reference it. The OAuth client Secrets in the table belong to the existing Apps and must already be bound; GPM does not generate App credentials.

For organization connectors, set `connectorManager.enabled=true` with a `versions.components.connector-manager` hold at or above `0.6.0-rc.1`. Set `connectorManager.commit.audience=agent-manager` to enable commit mode on an installation that already has the agent-manager GitHub grant, organization commit mode, and credential-api commit recipients. The chart derives the exchange configuration from the isolated `connector-manager-github-broker` client, whose only audience is the existing agent-manager App grant.

Skill-manager reuses the read-only `giantswarm-agent-skills` App. Its installation credential remains `skillManager.github.app.secretName`, for example `giantswarm-agent-skills-app`, alongside its separate OAuth client reference. Listings withhold private sources without requesting consent; reading or pinning a private skill can request the person's grant.

The rendered `github.enabled` accompanies `github.tokenExchange`; turning the exchange off removes the manager's `github` block, so commit mode is off. No input renders the GitHub App pin, and a former `<manager>.github.enabled` input is dropped when a request or a recorded action is read. Former top-level `githubTokenExchange` values are read as migration inputs and removed from the rendered values.

Start with `platformctl installation reconcile <installation> agent-platform --dry-run` and the manager's exchange input and version hold (for the model-manager, the hold only where the meta chart is held below `4.185.0-rc.1`). Review the entire diff and preserve an explicit range below agent-manager 3.x until its old values are migrated together with the version selection. Production rollout under giantswarm/giantswarm#39239 requires the real-App lab proof and confirmation of each installation dry run.

Manager-to-broker grant release is the temporary MCP deviation recorded in giantswarm/giantswarm#39213, with the upstream exit tracked in giantswarm/giantswarm#39102.

Model Manager and Skill Manager use `github.oauth.tokenExchange` in template
inputs. The renderer emits the compatible `github.tokenExchange` chart values
for installations that pin an older manager. Readback accepts either form.
