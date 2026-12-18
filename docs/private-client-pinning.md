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
