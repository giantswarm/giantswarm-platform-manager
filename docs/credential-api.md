# credential-api

The `agent-platform` definition runs credential-api on an installation with `credentialApi.enabled`.
credential-api is the page on `credentials.<baseDomain>` where a person writes a credential into a
Secret with their own sign-in. Managers open the operations, and `credentialApi.managers` lists them:
each is a ServiceAccount username with the `tenant-credential-<kind>-` prefixes it may ask for.

```sh
platformctl reconcile <installation> agent-platform --dry-run \
  --input credentialApi.enabled=true \
  --input 'credentialApi.managers={"system:serviceaccount:model-manager:model-manager": ["tenant-credential-model-"]}'
```

## What the definition renders

- The component and its values: `components.credential-api.enabled`, `credential-api.installation`
  and `credential-api.managers`. The meta chart derives the origin, the issuer, the Kubernetes
  audience and the route.
- The Dex client `credential-api` with the redirect URI
  `https://credentials.<baseDomain>/credentials/callback`, and `credential-api` in
  `dex-k8s-authenticator`'s `trustedPeers`. The sign-in asks Dex for the person's Kubernetes token,
  which credential-api keeps in its server-side session.
- A user `credential-api` on the platform Valkey (`muster-valkey`) with only its own keys and the
  four commands its session store uses: `resetchannels -@all ~credential-api:* +get +set +getdel +del`.
  The password is the key `credential-api-password` of `muster-valkey-credentials`.
- The namespace `agent-platform-credential-api` and the Secret `credential-api` in it:
  `client-secret` (the Dex client's secret), `session-key` (32 random bytes, base64) and `valkey-url`
  (`redis://credential-api:<password>@muster-valkey.agent-platform.svc:6379`).

## Turning it on where the platform already runs

`muster-valkey-credentials` is on record and encrypted, and the manager decrypts nothing. The plan
therefore cannot add `credential-api-password` to it on its own. The dry run shows how the value gets
there: either your vault puts it into the files before the commit, or the commit rotates muster's
Valkey credentials, which rewrites the Secret and restarts muster and its consumers.

## Known gap: a Valkey password change does not restart credential-api

credential-api reads its Secret once, at start, and its chart does not yet roll the pods when the
Secret changes. After a rotation of muster's credentials (which changes the Valkey password),
restart it by hand:

```sh
kubectl -n agent-platform-credential-api rollout restart deployment/credential-api
```

Until then it cannot reach Valkey, and sign-ins fail.
