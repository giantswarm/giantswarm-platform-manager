# External application entry

The agent-platform definition owns `klausGateway.a2aServer`. It is disabled by
default. When enabled it renders the upstream agentgateway `jwtAuthentication`
and `oauthTokenExchange` configuration, the exchange and audience clients, and
exchange-only OIDC connectors in Dex. The gateway can run without a Slack app.

Use the platformctl plan, approval and commit workflow to change an installation.
Do not hand-edit its rendered Dex configuration. This input depends on
[agent-platform #1511](https://github.com/giantswarm/agent-platform/pull/1511),
[Dex #106](https://github.com/giantswarm/dex/pull/106), and
[dex-app #591](https://github.com/giantswarm/dex-app/pull/591). The released chart,
Dex image and component version floors must carry those changes before rollout.

```yaml
tenants:
  platform:
    users: []
musterMcpServerViewers:
- kind: Group
  name: staff:agent-users
klausGateway:
  a2aServer:
    enabled: true
    staffConnectors: [staff]
    exchangeSecretRef:
      name: a2a-exchange
      key: client-secret
    issuers:
    - name: application-users
      issuer: https://identity.example.com
      audience: application
      allowedClients: [application]
      connectorId: a2a-application-users
      jwks:
        host: identity.example.com
        port: 443
        path: /keys
```

The operator supplies the exchange Secret with the same value in `agent-platform`
and Dex's namespace. Application clients reference existing Secrets in Dex's
namespace. The definition accepts references and never accepts or generates their
secret values.

Resource discovery and invocation use existing RBAC. Explicitly shared resources
remain accessible across organizations; an organization name is not an extra
permission boundary. The platform user list must be explicit and cannot contain
broad system groups; so must the MCP-server viewer list when it is set, and when
it is unset the viewers are the platform users. Existing interactive clients
use `staffConnectors`; exchange-only connectors must have different IDs. Each
hub's token-exchange client keeps only the connector its broker exchanges through,
so `installation.federation.connectors` must name every hub in
`installation.federation.hubs`. Other
values sources that register confidential clients must also restrict their grants
before `client_credentials` is enabled installation-wide.

For application identities, add `applications` entries with `id`, `name` and
`secretRef: {name, key}`. Include the installation's Dex in `issuers` with audience
`klaus-gateway-app`, the application IDs in `allowedClients`, and a distinct
exchange-only connector ID. The application requests the
`audience:server:client_id:klaus-gateway-app` scope alongside its required claims.
Only these application clients receive `client_credentials`; the exchange client
receives token exchange only. A reconcile reads the application references and
grant restrictions back from the Dex patch.

A `client_credentials` token carries no email, and kagent keys users by email.
The connector for the installation's own Dex therefore maps `preferred_username`
to a verified email, so the exchanged token carries the application's `name` as
its email. kagent and the Kubernetes API know the application by that name. The
application must request the `profile` scope, which puts the name in
`preferred_username`. Names must be unique, must not contain `@` and must not
start with `system:`, so an application can never take a person's email or a
name Kubernetes reserves. Outside issuers are not mapped.
Keying applications by issuer and `sub` instead is tracked in
[giantswarm/giantswarm#38860](https://github.com/giantswarm/giantswarm/issues/38860).

An application identity and a session reference do not authenticate an end user.
Customer backends use muster's backend OAuth flow and their own user access
tokens. Platform bearer tokens must not be forwarded to customer backends.
Independent security sign-off and an attributable customer operation remain
rollout and acceptance requirements.

Outside issuers require a Kubernetes OIDC username derived from Dex `sub`, read
from the cluster's record. Email usernames can collide with a staff identity even
when the external issuer has its own connector. The definition refuses an unknown
or email-based mapping unless the issuer sets `trustAssertedEmail: true`.

`trustAssertedEmail` accepts the issuer's email as the person's identity. Dex
copies the email claim from the issuer's token, so the issuer can act as anyone
whose email it asserts, staff included, in kagent and the Kubernetes API. Set it
only for an issuer run by the installation's own customer, after the customer
confirms that their identity provider never lets end users choose a verified
email. The customer's login connector on the same installation already carries
that trust. Platform-wide email authority is tracked in
[giantswarm/giantswarm#38860](https://github.com/giantswarm/giantswarm/issues/38860).

The definition prefixes external groups through the upstream OIDC
connector's `claimModifications.modifyGroupNames.prefix`, preserving groups from
the installation's own Dex. Existing RBAC bindings must match these identities.
The prefix also reaches muster's token exchanges to backend MCP servers: a
backend connector that admits users by group must list the prefixed groups
(`<connector>:<group>`) to admit outside users.

On a private installation the definition lets klaus-gateway fetch Dex's key set
from its private address (`klausGateway.a2aServer.token.allowPrivateIpJwksHosts`).
Changing the API's username mapping and its bindings needs a separately reviewed
migration; enabling this entry does not perform that migration. Live verification
must also prove that tokens without an end-user identity are refused.
