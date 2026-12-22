# credential-api

The `agent-platform` definition runs credential-api on an installation with `credentialApi.enabled`.
For GitOps-managed credentials, set `credentialApi.commit.recipients` to the approved age public
recipients from the repository's `.sops.yaml`. The definition preserves this allowlist across reconciles.
Commit mode requires the meta chart `4.191.0` or later. An empty list enables apply mode only.
credential-api is the page on `credentials.<baseDomain>` where a person writes a credential into a
Secret with their own sign-in. Managers open the operations, and `credentialApi.managers` lists them:
each is a ServiceAccount username with the `tenant-credential-<kind>-` prefixes it may ask for.

```sh
platformctl reconcile <installation> agent-platform --dry-run \
  --input credentialApi.enabled=true \
  --input 'credentialApi.managers={"system:serviceaccount:model-manager:model-manager": ["tenant-credential-model-"]}'
```

An explicit `credentialApi.managers` map replaces all managers read from the record. Include every
manager to keep; omitted entries are removed. To remove all managers, use
`--input 'credentialApi.managers={}'`. Omitting the input keeps the managers on record and changing
only this map preserves `credentialApi.enabled`.

## The cluster's API server

credential-api 0.10.0 and later writes a Secret by impersonating the person, so it must map an ID
token to the same Kubernetes user as the API server. The definition reads that mapping from
`global.controlPlane.oidc` in `management-clusters/<name>/cluster-app-manifests.yaml` and renders it as
`credential-api.claimMappings`. A different value in the installation's patch or in the running
release then shows as a difference. Where the record gives no mapping for the installation's Dex,
`credentialApi.enabled` is refused with the reason: a guessed mapping could impersonate someone else.

`credentialApi.enabled` is refused where an audit rule of the cluster's own
(`cluster.internal.advancedConfiguration.controlPlane.apiServer.auditPolicy.extraRules`) logs Secrets
at `Request` or `RequestResponse`, since every credential would land in the audit log.

Both are read from the record. A change made by hand on a control plane node is not seen.

## What the definition renders

- The component and its values: `components.credential-api.enabled`, `credential-api.installation`
  and `credential-api.managers`. The meta chart derives the origin, the issuer, the Kubernetes
  audience and the route.
- The Dex client `credential-api` with the redirect URI
  `https://credentials.<baseDomain>/credentials/callback` and the grant `authorization_code` only
  (credential-api asks for no `offline_access`), whatever the installation allows its other clients, and `credential-api` in
  `dex-k8s-authenticator`'s `trustedPeers`. The sign-in asks Dex for the person's Kubernetes token,
  which credential-api keeps in its server-side session.
- A user `credential-api` on the platform Valkey (`valkey`) with only its own keys and the
  four commands its session store uses: `resetchannels -@all ~credential-api:* +get +set +getdel +del`.
  Its password is in the Secret `credential-api-valkey` in `flux-giantswarm`. The Valkey HelmRelease
  reads it through `valuesFrom` into `valkey.auth.aclUsers.credential-api.password`. The Valkey chart
  takes that inline password because `valkey-credentials` has no key for the user, and a change
  of it restarts Valkey (the chart's checksum of its own auth Secret). The password also lands in that
  auth Secret and in Helm's release record, both in `agent-platform`, beside
  `valkey-credentials`.
- The namespace `agent-platform-credential-api` and the Secret `credential-api` in it:
  `client-secret` (the Dex client's secret), `session-key` (32 random bytes, base64) and `valkey-url`
  (`redis://credential-api:<password>@muster-valkey.agent-platform.svc:6379`).
- credential-api's credentials revision: a key `credentials-revision` of the Secret `credential-api`
  and the Secret `credential-api-credentials-revision` in `flux-giantswarm`. Flux watches that Secret,
  and the credential-api HelmRelease reads it into the pod annotation
  `credential-api-credentials-revision`. A rotation of any of credential-api's values draws a new
  revision and rolls the pods, which read `client-secret` and `session-key` once, at start.

credential-api needs the meta chart 4.188.0 or later, which installs credential-api 0.2:
0.1's values schema refuses the pod annotation.

Every value is in a file of its own, so turning credential-api on where the platform already runs
needs no vault step and no rotation: the commit draws them all.
