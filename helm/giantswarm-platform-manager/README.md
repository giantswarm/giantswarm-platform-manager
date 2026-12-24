# giantswarm-platform-manager

Giant Swarm's platform manager — an MCP server behind muster that enables, reconciles and verifies platform capabilities on the registry's installations as the person, every write a pull request to the installation's GitOps repository

The chart deploys the server as one Deployment behind a ClusterIP Service. The
server holds no state and no token of its own: behind muster every request
carries the person's GitHub user token — their authorization of the GitHub App
`giantswarm-platform-manager`, pinned as the authorization server on the
`MCPServer` the chart renders with `muster.mcpServer.enabled` and
`oauth.enabled` — and every write lands as that person.

Giant Swarm-specific: it manages the giantswarm org's installations and ships
as its own app on the hub installation, not as a component of the
`agent-platform` meta chart.

With `live.enabled` the same registration serves `verify_installation` and
`watch_action`, which read an installation as the person: the `MCPServer`
sets `auth.forwardIdentity: true` (muster ≥ 5.31.0), so muster puts the
person's platform ID token in `X-Muster-Id-Token` on every call next to the
user token, and the server
verifies it against `live.issuer`, `live.audiences` and
`muster.mcpServer.requiredAudiences` over the issuer's HTTPS key set. A call
without a valid identity token is refused by the live tools, naming the
header; every other tool answers with the user token alone.

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| global | object | `{}` | Platform-wide values an umbrella chart shares with every component and Helm forwards here; this chart reads none of them. |
| replicaCount | int | `1` | Number of replicas. The server holds no state; more than one is fine. |
| revisionHistoryLimit | int | `3` | Old ReplicaSets the Deployment keeps (Kubernetes' default is 10). Superseded pod templates leave no stale policy findings behind. |
| image.registry | string | `"gsoci.azurecr.io"` | Image registry. |
| image.repository | string | `"giantswarm/giantswarm-platform-manager"` | Image repository. |
| image.pullPolicy | string | `"IfNotPresent"` | Image pull policy. |
| image.tag | string | `""` | Image tag. Defaults to the chart appVersion. |
| imagePullSecrets | list | `[]` | Image pull secrets. |
| nameOverride | string | `""` | Override the chart name. |
| fullnameOverride | string | `""` | Override the fully qualified app name. |
| mcp.path | string | `"/mcp"` | MCP streamable-HTTP endpoint path. |
| mcp.allowedHosts | list | `[]` | Host header values the server is reached by (MCP_ALLOWED_HOSTS). Empty: only a request on a loopback listener has its Host checked. With any listed, every request's Host must be one of them or a loopback host, the Service name muster calls included. |
| mcp.allowedOrigins | list | `[]` | Browser origins trusted for cross-origin MCP requests (MCP_ALLOWED_ORIGINS), each scheme://host[:port]. Empty: a browser request from another origin is refused. |
| github.apiURL | string | `""` | GitHub API base URL the caller's calls go to; empty is api.github.com. |
| registry.repository | string | `"giantswarm/github"` | Repository (`owner/repo`) holding the installations catalog, read as the caller: the GitHub App `giantswarm-platform-manager` must be installed on it with contents read. |
| registry.path | string | `"catalog/installations.yaml"` | Path of the installations catalog in that repository: a Backstage catalog file, one `Resource` of type `installation` per installation. |
| hub | string | `""` | Name of the hub installation this manager runs on. Its management-clusters repository holds the Dev Portal's app-config the registry also reads, and the hub side of every capability lands in its repositories. Empty leaves `list_installations` refusing with the reason; `get_info` reports `registry.configured: false`. |
| actions.enabled | bool | `true` | Keep the Action records — one `Action` (`platform-manager.giantswarm.io/v1alpha1`) per enablement or reconcile a person commits: actor, installations, capability, inputs, pull requests, approval, rollout, probes, result — as custom resources in the release namespace, read and written with the pod's ServiceAccount (the CRD, a Role and its binding are rendered). Off: no ServiceAccount token is mounted, `get_action` and `list_actions` refuse with the reason and `get_info` reports `actions.configured: false`. |
| actions.installCRD | bool | `true` | Render the `actions.platform-manager.giantswarm.io` CRD from the chart's templates (so upgrades follow the chart). Off when the CRD is delivered separately. |
| actions.governanceRecordPolicy | bool | `true` | Render a ValidatingAdmissionPolicy and its binding that let only this release's ServiceAccount write the reviewed-governance records (`governancerecords.platform-manager.giantswarm.io`). Needs Kubernetes 1.30 or later. |
| approvals.gatewayURL | string | `""` | klaus-gateway's base URL as reached from the pod (for example `http://klaus-gateway.agent-platform.svc:8080`): the team-review endpoint an action's approval request goes to. Empty refuses `mode: commit` (nothing is committed that no one can approve); `get_info` reports `approvals.configured: false`. The requests carry the pod's projected ServiceAccount token in the gateway's audience; the gateway's `reviews.allowedCallers` must name this ServiceAccount. The gateway must be klaus-gateway v4.19.0 or newer: older ones refuse the review's `summary` field, so no review could be posted. |
| approvals.team | string | `""` | The team whose members decide, as the gateway names it. |
| approvals.channel | string | `""` | The capability-owning team's channel the reviews land in (a Slack channel ID). |
| approvals.noticeChannel | string | `""` | The channel told, without buttons, once an action's change is applied on a customer installation: who, what, why and the account engineer (the Account Engineers' channel ID); it never sees the review. Must differ from `channel`; empty sends no notice. |
| approvals.standupChannel | string | `""` | The owning team's standup channel (a Slack channel ID): an action on Giant Swarm's test installations alone (the hub's customer's, not the hub) needs no review, and its merge is told here in one sentence. Empty refuses `mode: commit` on test installations; the hub and customer installations keep the review. |
| approvals.governanceTeam | string | `""` | The GitHub team (`org/team`) whose active members approve an action that changes an installation's governance. Empty: none can be approved. |
| approvals.audience | string | `"klaus-gateway"` | Audience of the projected ServiceAccount token the requests carry: the gateway's TokenReview audience. |
| live.enabled | bool | `false` | Serve the live tools `verify_installation` and `watch_action` on `mcp.path`, beside every other tool: they read an installation through muster as the person the platform ID token muster forwards next to the bearer names (`X-Muster-Id-Token`). The chart's `MCPServer` then sets `auth.forwardIdentity: true`, which needs muster ≥ 5.31.0 and `oauth.enabled`. A call without a valid identity token is refused by the live tools, naming the header; the GitHub tools answer as before. Off: the live tools are not served, the live dimensions of every verify read not checked, and `get_info` reports `live.configured: false`. |
| live.issuer | string | `""` | Issuer of the forwarded tokens: the platform identity provider's, `https://dex.<base domain>/dex` on an installation. Required with `live.enabled`. |
| live.audiences | list | `[]` | OAuth clients whose ID tokens the live tools accept: a person's forwarded token names the client they signed in with, so this lists the platform's own client (`agent-platform` on the platform) and every other client people reach muster through (a developer portal's). The server trusts the union of this list and `muster.mcpServer.requiredAudiences`: every forwarded token carries the required audiences by construction. The union must name at least one audience with `live.enabled`; the chart refuses to render otherwise. |
| live.jwksURL | string | `""` | The issuer's key set, an `https://` URL; empty reads it from the issuer's OpenID discovery document (an `https://` issuer on a public address). The key set is read over TLS only: a plain-`http://` URL is refused by the chart and at start-up, never fallen back from. An in-cluster identity provider is named by the Service name its certificate carries — `https://dex.dex.svc.cluster.local:5556/dex/keys` in a lab — with `caSecret` for the CA the certificate chains to. The issuer's host and this URL's host may resolve to a private address (RFC 1918, RFC 4193); loopback and link-local stay refused. |
| live.allowPrivateIPJWKS | bool | `false` | Deprecated, no effect: the issuer's host and the `jwksURL` host may resolve to a private address without it. Still accepted; the server logs a warning when it is set. |
| live.caSecret | string | `""` | Secret in the release namespace with a PEM bundle under `ca.crt` the issuer's certificate chains to (a lab CA); empty is the system trust. |
| live.requestStateSecret | object | `{"key":"key","name":"","previousKey":""}` | Existing Secret in the release namespace with the 32-byte key (base64 or hex) that seals the requestState of a muster sign-in `verify_installation` relays to a caller that declares URL mode elicitation, mounted as `OAUTH_REQUEST_STATE_KEY_FILE`; `previousKey` names the Secret's key holding the key before a rotation, mounted as `OAUTH_REQUEST_STATE_PREVIOUS_KEY_FILE`. Each server has its own key. Empty name: no key, and the sign-in stays in the result's not-read checks. |
| live.muster.url | string | `""` | muster's own MCP endpoint as reached from the pod: where a live read loops back to with the person's token. Empty derives `http://muster.<namespace>.svc.cluster.local:8090/mcp` in the release namespace. |
| live.muster.kubernetesFamily | string | `"kubernetes"` | The muster family the installations' kubernetes tools are aggregated under — the tools are `x_<family>_get`, `_list` and `_api_resources` — and the family's argument that selects the installation. The platform's agent-platform-mcps chart registers every installation's mcp-kubernetes under the family `kubernetes` with `management_cluster`; a lab with one singleton server names it (`mcp-kubernetes`) and leaves the argument empty. |
| live.muster.kubernetesInstanceArg | string | `"management_cluster"` | The family's instance argument; empty for a singleton server. |
| live.muster.kubernetesMember | string | `"{{ .Installation }}-mcp-kubernetes"` | The family member that serves an installation, by muster's server name: a template over `{{ .Installation }}`. muster routes a family's tool to the member whose server name the instance argument carries, never by the installation's name; the platform's agent-platform-mcps chart names every installation's mcp-kubernetes `<installation>-mcp-kubernetes`. |
| oauth.enabled | bool | `false` | Require a GitHub user token as the bearer of every MCP request, verified with `GET /user`; the server then acts as that person. Behind muster the token is the person's own: muster runs the consent for the GitHub App `giantswarm-platform-manager` once (the MCPServer's `authorizationServer` pin under `muster.mcpServer.auth`), stores and refreshes the user token and puts it on every call. Off: anonymous — no caller, nothing acts as a person, the tools say so; only for a server nothing but a trusted proxy can reach. |
| oauth.baseURL | string | `""` | URL muster reaches this server at, without the MCP path: the resource of its OAuth protected-resource metadata. Empty derives the in-cluster Service URL, `http://<fullname>.<namespace>.svc.cluster.local:<service.port>`. |
| muster.mcpServer.enabled | bool | `false` | Register this server with muster by rendering an `mcpservers.muster.giantswarm.io` CR in the release namespace. Tools then appear as `x_<name>_<tool>`. |
| muster.mcpServer.name | string | `"giantswarm-platform-manager"` | MCPServer CR name (drives the tool prefix). |
| muster.mcpServer.displayName | string | `"Platform Manager"` | Name the Dev Portal shows for this server, rendered as the MCPServer's `ui.giantswarm.io/display-name` annotation. Empty renders no annotation. |
| muster.mcpServer.autoStart | bool | `true` | Start the server connection when muster initializes. |
| muster.mcpServer.timeout | int | `180` | Seconds muster waits for one call before it cancels it (the CR's `spec.timeout`; muster's own default is 30, the CRD allows 1–300). 180 for the longest call: a verify reads every object of the definition's probes through muster and the installation's mcp-kubernetes within the one call, and a write in `mode: commit` renders the change and opens the pull request within it. |
| muster.mcpServer.description | string | `"Giant Swarm's platform manager — platform capabilities on the registry's installations, every write as the person"` | Human-readable description shown by muster. |
| muster.mcpServer.labels | object | `{}` | Extra labels on the MCPServer CR. |
| muster.mcpServer.auth | object | `{"authorizationServer":{"authorizationEndpoint":"https://github.com/login/oauth/authorize","clientCredentialsSecretRef":{"name":"giantswarm-platform-manager-oauth-client","namespace":""},"expectedIssuer":"https://github.com/login/oauth","grantScope":"subject","issuer":"https://github.com/apps/giantswarm-platform-manager","scopes":"","tokenEndpoint":"https://github.com/login/oauth/access_token"}}` | How muster authenticates to this server; rendered only with `oauth.enabled`: `auth.type: oauth` with the GitHub App `giantswarm-platform-manager` pinned as the authorization server — the pattern of the `github` and `pro` servers on the platform. GitHub publishes no discovery document, so the endpoints are named; the App's client credentials come from a Secret; no `scopes` for GitHub (the App's permissions are the App's), a `scopes` value for an authorization server that needs one. muster runs the consent once per person and puts their user token on every call. With `live.enabled` the CR also sets `forwardIdentity: true`: muster puts the person's platform ID token in `X-Muster-Id-Token` on every call, next to the user token. |
| muster.mcpServer.auth.authorizationServer.issuer | string | `"https://github.com/apps/giantswarm-platform-manager"` | The issuer identity the person's grant is filed under: the App's own, so the login App's GitHub grant stays separate. |
| muster.mcpServer.auth.authorizationServer.expectedIssuer | string | `"https://github.com/login/oauth"` | The issuer the authorization server puts in the RFC 9207 `iss` parameter of its authorization response — GitHub's is `https://github.com/login/oauth` for every App, while `issuer` stays the App's own identity the grant is filed under. Empty omits the field. |
| muster.mcpServer.auth.authorizationServer.authorizationEndpoint | string | `"https://github.com/login/oauth/authorize"` | GitHub's authorize endpoint. |
| muster.mcpServer.auth.authorizationServer.tokenEndpoint | string | `"https://github.com/login/oauth/access_token"` | GitHub's token endpoint. |
| muster.mcpServer.auth.authorizationServer.scopes | string | `""` | The OAuth `scope` parameter of the authorization request (space-separated), only for an authorization server that needs one — a Dex standing in for GitHub in a lab takes `openid profile email offline_access`. Leave empty for GitHub: a GitHub App's permissions are the App's, and the token endpoint takes no scope. Empty omits the field. |
| muster.mcpServer.auth.authorizationServer.clientCredentialsSecretRef.name | string | `"giantswarm-platform-manager-oauth-client"` | Secret with the App's OAuth client under `client-id` and `client-secret`. |
| muster.mcpServer.auth.authorizationServer.clientCredentialsSecretRef.namespace | string | `""` | Namespace of that Secret; empty is the release namespace. |
| muster.mcpServer.auth.authorizationServer.grantScope | string | `"subject"` | `subject`: the grant belongs to the person, not to one login session — every session of theirs (the portal, an agent, a Slack click) carries the same token. |
| muster.mcpServer.requiredAudiences | list | `[]` | Audiences the forwarded ID token must carry, rendered as the CR's `spec.auth.requiredAudiences` with `live.enabled`: muster requests them from the identity provider at login as cross-client audiences, so every token it forwards carries them whichever client the person signed in with (`dex-k8s-authenticator` on Giant Swarm installations, the audience the platform's other forwarded-token servers require). Trusted by the server next to `live.audiences`. People sign in again after a change. |
| serviceAccount.create | bool | `true` | Create a ServiceAccount. |
| serviceAccount.annotations | object | `{}` | Annotations on the ServiceAccount. |
| serviceAccount.name | string | `""` | ServiceAccount name (generated when empty). |
| podAnnotations | object | `{}` | Annotations on the pod. |
| podLabels | object | `{}` | Labels on the pod. |
| podSecurityContext | object | `{"fsGroup":1000,"runAsGroup":1000,"runAsNonRoot":true,"runAsUser":1000,"seccompProfile":{"type":"RuntimeDefault"}}` | Pod security context. |
| securityContext | object | `{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true,"runAsGroup":1000,"runAsNonRoot":true,"runAsUser":1000,"seccompProfile":{"type":"RuntimeDefault"}}` | Container security context. |
| service.type | string | `"ClusterIP"` | Service type. |
| service.port | int | `8080` | Service port (the container listens on 8080). |
| resources | object | `{"limits":{"cpu":"500m","ephemeral-storage":"128Mi","memory":"256Mi"},"requests":{"cpu":"50m","ephemeral-storage":"32Mi","memory":"64Mi"}}` | Container resources. `ephemeral-storage` bounds the `/tmp` emptyDir the read-only root filesystem leaves writable: the server keeps nothing there beyond the Go runtime's incidental temporary files (every write goes to GitHub's API), and policies require both fields on an emptyDir's container. |
| extraArgs | list | `[]` | Extra container arguments. |
| extraEnv | list | `[]` | Extra environment variables. |
| nodeSelector | object | `{}` | Node selector. |
| tolerations | list | `[]` | Tolerations. |
| affinity | object | `{}` | Affinity. |
