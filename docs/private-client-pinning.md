# Private platform client metadata

On private installations the renderer pins klaus-gateway's client document in
Muster and Muster's client document in mcp-kubernetes. Pinned clients do not
require a metadata fetch. Public CIMD clients remain supported; the renderer
does not enable `restrictClientMetadata`.

Deploy Muster 5.64.0 or later and mcp-kubernetes 1.16.0 or later before applying
the generated pins. Existing private-address permissions remain present.
Their removal requires a separate client-coverage review and rollout.

## Model Manager sign-in

Set `modelManager.oauth.dexClient.enabled=true` on an Agent Platform chart line 4
release that supports this input. Leave `modelManager.github.oauth.tokenExchange.enabled`
off because the GitHub broker requires Muster to forward the Dex ID token.
The renderer registers the `model-manager`
Dex client at `https://model-manager.<base-domain>/oauth/callback`, trusts it
for the Kubernetes audience, and provisions matching client Secrets for Dex
and Model Manager. A dedicated Valkey user and prefix retain sign-ins across
Model Manager restarts. On private installations the renderer also pins Muster's client
document in Model Manager. Run `platformctl installation reconcile
<installation> agent-platform --dry-run --input modelManager.oauth.dexClient.enabled=true`
to review the generated changes before applying them.

For Model Manager to hold the caller's GitHub grant, use Agent Platform
`4.208.0-rc.7` or later and Model Manager `2.2.0-rc.10` or later. Set
`modelManager.github.oauth.client.id` and
`modelManager.github.oauth.client.secretKeyRef.{name,key}` alongside dedicated
sign-in. Register `https://model-manager.<base-domain>/connect/github/callback`
on the GitHub App and install the App on the GitOps repositories it may write.

## Skill Manager GitHub grants

Use Agent Platform `4.205.0` or later and Skill Manager `0.8.0-rc.1` or later.
Set `skillManager.github.oauth.client.id` and
`skillManager.github.oauth.client.secretKeyRef.{name,key}` alongside the
installation App configured at `skillManager.github.app.secretName`.
Register `https://skill-manager.<base-domain>/connect/github/callback` on the
GitHub App. The existing token exchange can stay enabled during the cutover.

## Toolchain Manager GitHub grants

Use the Agent Platform release that derives the Toolchain Manager's
authorization server and OAuth storage (not released yet), with Toolchain
Manager `0.8.0` or later. Set `toolchainManager.github.oauth.client.id` and
`toolchainManager.github.oauth.client.secretKeyRef.{name,key}`. The renderer
registers the `toolchain-manager` Dex client at
`https://toolchain-manager.<base-domain>/oauth/callback` and `/connect/github`,
provisions its client Secrets and a dedicated Valkey user, and keeps the
installation's own `toolchain-manager` values. Register
`https://toolchain-manager.<base-domain>/connect/github/callback` on the
GitHub App.
