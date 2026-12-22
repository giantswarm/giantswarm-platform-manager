package agentplatform

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"filippo.io/age"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// CredentialAPI is the person's choice of credential-api
// (credentialApi.*): the switch and the managers that open operations, each
// a ServiceAccount username with the Secret name prefixes it may ask for.
type CredentialAPI struct {
	Enabled  bool                `json:"enabled"`
	Managers map[string][]string `json:"managers"`
	Commit   CredentialAPICommit `json:"commit"`
}

type CredentialAPICommit struct {
	Recipients []string `json:"recipients"`
}

// The input's fields, by schema path.
const (
	inputCredentialAPI           = "credentialApi.enabled"           // #nosec G101 -- an input's name, not a value
	inputCredentialAPIManagers   = "credentialApi.managers"          // #nosec G101 -- an input's name, not a value
	inputCredentialAPIRecipients = "credentialApi.commit.recipients" // #nosec G101 -- an input's name, not a value
)

// componentCredentialAPI is credential-api's component in the meta chart,
// its chart values key, its Dex client id and the name of its Secret.
const componentCredentialAPI = "credential-api" // #nosec G101 -- a component's name, not a value

// credentialAPINamespace is where the meta chart installs credential-api
// and where it reads its Secret.
const credentialAPINamespace = "agent-platform-credential-api"

// credentialAPIChart is the first stable meta chart that installs
// credential-api 0.2, whose chart takes podAnnotations; 0.1's closed schema
// refuses the credentials revision's annotation. Stable, so that an
// installation following stable releases only resolves it.
const credentialAPIChart = "4.188.0" // #nosec G101 -- a chart version, not a value

const credentialAPICommitChart = "4.191.0"

// credentialAPIImpersonation is the first credential-api release that writes
// Secrets by impersonating its own ServiceAccount
// (giantswarm/credential-api#101): its sign-in asks Dex for no Kubernetes
// audience, so dex-k8s-authenticator need not trust its client.
const credentialAPIImpersonation = "0.10.0"

// credentialAPIImpersonationChart is the first meta chart whose
// components.credential-api.versionRange starts at credentialAPIImpersonation
// (giantswarm/agent-platform#1752).
const credentialAPIImpersonationChart = "4.208.0-rc.20" // #nosec G101 -- a chart version, not a value

// credentialAPIImpersonationRelease is the stable meta chart release at or
// above credentialAPIImpersonationChart, the one an installation following
// stable releases only resolves; empty while none is released.
const credentialAPIImpersonationRelease = ""

// credentialAPIRevisionSecret carries credential-api's credentials revision
// in the Flux namespace for the credential-api HelmRelease (valuesFrom),
// which takes it into credentialAPIRevisionAnnotation and so rolls the pods;
// the revision is also a key of credential-api's Secret, the shape of
// kagent's.
const credentialAPIRevisionSecret = "credential-api-credentials-revision" // #nosec G101 -- a Secret name, not a value

// credentialAPIRevisionAnnotation is the pod annotation the credential-api
// chart renders the revision into. The key carries no dot: Flux reads a
// targetPath as a Helm --set path.
const credentialAPIRevisionAnnotation = "podAnnotations.credential-api-credentials-revision" // #nosec G101 -- a values path, not a value

// credentialAPIValkeyUser is credential-api's user on the platform Valkey,
// and credentialAPIValkeyPermissions its ACL: its own key prefix and the
// four commands its session store issues, no channels.
const (
	credentialAPIValkeyUser        = "credential-api" // #nosec G101 -- a user name, not a value
	credentialAPIValkeyPermissions = "resetchannels -@all ~credential-api:* +get +set +getdel +del"
)

// credentialAPIValkeySecret holds credential-api's Valkey password in the
// Flux namespace, where the Valkey HelmRelease reads it into the user's
// inline password. muster's Valkey Secret has no key for the user, so the
// Valkey takes the inline one, and a change of it rolls the Valkey through
// the chart's checksum of its own auth Secret.
const credentialAPIValkeySecret = "credential-api-valkey" // #nosec G101 -- a Secret name, not a value

// credentialPrefix opens every Secret name a manager may ask credential-api for.
const credentialPrefix = "tenant-credential-" // #nosec G101 -- a Secret name prefix, not a value

// credentialAPI says whether credential-api runs on the installation;
// checkCredentialAPI has refused it where it cannot.
func (in *Input) credentialAPI() bool { return in.CredentialAPI.Enabled }

// CredentialAPIOrigin is the origin of credential-api's page on the
// installation of base domain baseDomain: the person's browser opens it
// there directly, a private installation's included.
func CredentialAPIOrigin(baseDomain string) string {
	return "https://credentials." + baseDomain
}

// credentialAPIPeer says whether dex-k8s-authenticator trusts credential-api's
// client as a peer: credential-api runs, and the installation may run a
// release below credentialAPIImpersonation, whose sign-in asks for the
// person's Kubernetes token. A versions.components.credential-api hold
// decides by its floor; without one, a versions.chart hold by its floor
// against credentialAPIImpersonationChart; without either, the newest
// release the installation follows decides: the release candidates are past
// credentialAPIImpersonationChart, the stable releases past it once
// credentialAPIImpersonationRelease names one. A hold whose floor cannot be
// read keeps the peer.
func (in *Input) credentialAPIPeer() bool {
	if !in.credentialAPI() {
		return false
	}
	if hold := in.Versions.Components[componentCredentialAPI]; hold != "" {
		return !floorAtLeast(hold, credentialAPIImpersonation)
	}
	if hold := in.Versions.Chart; hold != "" {
		return !floorAtLeast(hold, credentialAPIImpersonationChart)
	}
	return !in.ReleaseCandidates && credentialAPIImpersonationRelease == ""
}

// credentialAPIRedirectURI is where Dex sends credential-api's sign-in back to.
func (in *Input) credentialAPIRedirectURI() string {
	return CredentialAPIOrigin(in.Installation.BaseDomain) + "/credentials/callback"
}

// credentialAPIGrants are the grants of credential-api's Dex client: the
// person's sign-in alone. credential-api asks for no offline_access, so Dex
// issues it no refresh token, and nothing an installation-wide grant adds.
func credentialAPIGrants() []string {
	return []string{a2aAuthorizationCodeGrant}
}

// credentialAPIValkeyPassword is credential-api's Valkey password.
func (in *Input) credentialAPIValkeyPassword() render.SecretKey {
	return in.generated("password", "credential-api-valkey-password", render.Alphanumeric, 32)
}

// credentialAPIValkeyRefs hands credential-api's Valkey password to the
// Valkey HelmRelease as the user's inline password.
func credentialAPIValkeyRefs() []render.Map {
	return []render.Map{{e("kind", "Secret"), e("name", credentialAPIValkeySecret), e("valuesKey", "password"),
		e("targetPath", "valkey.auth.aclUsers."+credentialAPIValkeyUser+".password")}}
}

// ClaimMappings is how an API server maps an ID token to a Kubernetes user, as
// a structured authentication issuer's claimMappings. Groups with an empty
// claim: no groups are read.
type ClaimMappings struct {
	Username PrefixedClaim `json:"username"`
	Groups   PrefixedClaim `json:"groups"`
}

// PrefixedClaim is a claim and the prefix put before its value.
type PrefixedClaim struct {
	Claim  string `json:"claim"`
	Prefix string `json:"prefix"`
}

// Input is m in the shape of the definition's installation input.
func (m ClaimMappings) Input() map[string]any {
	claim := func(c PrefixedClaim) map[string]any { return map[string]any{"claim": c.Claim, "prefix": c.Prefix} }
	return map[string]any{"username": claim(m.Username), "groups": claim(m.Groups)}
}

func (m ClaimMappings) values() render.Map {
	claim := func(c PrefixedClaim) render.Map { return render.Map{e("claim", c.Claim), e("prefix", c.Prefix)} }
	return render.Map{e("username", claim(m.Username)), e("groups", claim(m.Groups))}
}

// usernamesFromSub says whether the API server takes its usernames from Dex's
// sub; false where the record does not say.
func (in *Input) usernamesFromSub() bool {
	m := in.Installation.APIServerClaimMappings
	return m != nil && m.Username.Claim == "sub"
}

// credentialAPIImpersonates says whether every credential-api release the
// installation may run writes a Secret by impersonating the person, and so
// takes claimMappings; an older chart's closed schema refuses the key.
func (in *Input) credentialAPIImpersonates() bool {
	return in.credentialAPI() && !in.credentialAPIPeer()
}

// credentialAPIValues appends credential-api's values to the configmap
// patch: the installation's name, the API server's claim mappings on record,
// which decide whom credential-api impersonates, and the managers. The meta chart derives
// the origin, the issuer, the Kubernetes audience and the route's parents.
func (in *Input) credentialAPIValues(m render.Map) render.Map {
	if !in.credentialAPI() {
		return m
	}
	v := render.Map{e("installation", in.Installation.Name)}
	if m := in.Installation.APIServerClaimMappings; m != nil && in.credentialAPIImpersonates() {
		v = append(v, e("claimMappings", m.values()))
	}
	if len(in.CredentialAPI.Commit.Recipients) > 0 {
		v = append(v, e("commit", render.Map{e("recipients", in.CredentialAPI.Commit.Recipients)}))
	}
	if len(in.CredentialAPI.Managers) > 0 {
		managers := render.Map{}
		for _, sa := range slices.Sorted(maps.Keys(in.CredentialAPI.Managers)) {
			managers = append(managers, e(sa, in.CredentialAPI.Managers[sa]))
		}
		v = append(v, e("managers", managers))
	}
	return append(m, e(componentCredentialAPI, v))
}

// credentialAPISecrets adds credential-api's namespace and Secret to the
// platform extras, its credentials revision for its HelmRelease, and its
// Valkey password for the Valkey HelmRelease. The
// namespace is rendered so the Secret applies before helm-controller first
// installs the release. The Valkey URL carries credential-api's own user and
// the same password.
func (in *Input) credentialAPISecrets(r *render.Result, add func(file string, f render.File)) {
	if !in.credentialAPI() {
		return
	}
	add(credentialAPINamespace+"-namespace.yaml", yamlFile(render.Map{
		e("apiVersion", "v1"), e("kind", "Namespace"),
		e("metadata", render.Map{e("name", credentialAPINamespace), e("labels", teamLabels)}),
	}))
	passwordKey := in.credentialAPIValkeyPassword()
	add(credentialAPIValkeySecret+".yaml", render.Secret(credentialAPIValkeySecret, fluxNamespace, teamLabels, passwordKey))
	password := passwordKey.Generated
	url := "redis://" + credentialAPIValkeyUser + ":%s@muster-valkey." + platformNamespace + ".svc:6379"
	revision := in.generatedName(credentialAPIRevisionSecret)
	keys := []render.SecretKey{
		render.DexClientSecretKey("client-secret", in.generatedName("credential-api-dex-client-secret")),
		in.generated("session-key", "credential-api-session-key", render.Base64, 32),
		render.EmbeddedKey("valkey-url", url, password.Name, password.Kind, password.Length),
		render.GeneratedKey("credentials-revision", revision, render.Alphanumeric, revisionLength),
	}
	// Every value credential-api reads rolls its pods with the revision.
	r.Revision(revision, keys...)
	add(componentCredentialAPI+".yaml", render.Secret(componentCredentialAPI, credentialAPINamespace, teamLabels, keys...))
	add(credentialAPIRevisionSecret+".yaml", render.Secret(credentialAPIRevisionSecret, fluxNamespace, teamLabels,
		render.GeneratedKey(revisionKey, revision, render.Alphanumeric, revisionLength)))
	add(dexClientSecretFile(componentCredentialAPI), dexClientSecret(componentCredentialAPI, in.generatedName("credential-api-dex-client-secret")))
}

// checkCredentialAPI refuses credential-api where the installation cannot
// run it, and a managers list credential-api would refuse at start: the
// managers without the switch, off the 4 chart line, a cluster whose audit
// log takes Secret values, one whose claim mappings are not known where
// credential-api impersonates people, a meta chart this
// installation does not resolve at or above credentialAPIChart, a manager
// that is no ServiceAccount username or has no prefix, a prefix that is not
// tenant-credential-<kind>- with kind a DNS label, and two managers whose
// prefixes overlap.
func (in *Input) checkCredentialAPI() error {
	c := in.CredentialAPI
	if !c.Enabled {
		if len(c.Commit.Recipients) > 0 {
			return refuse(fmt.Sprintf("%s requires %s", describe(inputCredentialAPIRecipients), describe(inputCredentialAPI)))
		}
		if len(c.Managers) > 0 {
			return refuse(fmt.Sprintf("%s renders with %s only; turn it on, or leave the managers out", describe(inputCredentialAPIManagers), describe(inputCredentialAPI)))
		}
		return nil
	}
	if in.Installation.ChartLine != lineFour {
		return in.refuseOffLineFour(inputCredentialAPI)
	}
	if in.Installation.AuditsSecretValues {
		return refuse(fmt.Sprintf("%s: an audit rule of this cluster logs Secrets above the Metadata level, so every credential a person enters lands in the audit log; keep Secrets at Metadata in cluster.internal.advancedConfiguration.controlPlane.apiServer.auditPolicy.extraRules (management-clusters/%s/cluster-app-manifests.yaml)", describe(inputCredentialAPI), in.Installation.Name))
	}
	if reason := in.Installation.APIServerClaimMappingsError; reason != "" && in.credentialAPIImpersonates() {
		return refuse(fmt.Sprintf("%s: credential-api writes Secrets as the Kubernetes user the API server maps the person's ID token to, and that mapping is not known: %s; record the issuer of the installation's Dex under global.controlPlane.oidc", describe(inputCredentialAPI), reason))
	}
	if !resolvable(credentialAPIChart, in.Versions.Chart, in.ReleaseCandidates) {
		return refuse(fmt.Sprintf("%s needs the meta chart %s or later%s, and this installation resolves the meta chart from %s; move or lift the hold, or wait for the stable release", describe(inputCredentialAPI), credentialAPIChart, candidate(credentialAPIChart), orRange(in.Versions.Chart, in.chartSemver())))
	}
	if len(c.Commit.Recipients) > 0 && !resolvable(credentialAPICommitChart, in.Versions.Chart, in.ReleaseCandidates) {
		return refuse(fmt.Sprintf("%s needs the meta chart %s or later; move or lift the hold", describe(inputCredentialAPIRecipients), credentialAPICommitChart))
	}
	for index, recipient := range c.Commit.Recipients {
		if _, err := age.ParseX25519Recipient(recipient); err != nil { //nolint:staticcheck // The chart accepts X25519 recipients.
			return refuse(fmt.Sprintf("%s entry %d must be an age X25519 public recipient", describe(inputCredentialAPIRecipients), index+1))
		}
	}
	owners := map[string]string{}
	for _, manager := range slices.Sorted(maps.Keys(c.Managers)) {
		if !serviceAccountUsername(manager) {
			return refuse(fmt.Sprintf("%s names %q, which is no ServiceAccount username (system:serviceaccount:<namespace>:<name>)", describe(inputCredentialAPIManagers), manager))
		}
		prefixes := c.Managers[manager]
		if len(prefixes) == 0 {
			return refuse(fmt.Sprintf("%s gives %s no prefix; a manager asks for Secrets under at least one", describe(inputCredentialAPIManagers), manager))
		}
		for _, prefix := range prefixes {
			kind := strings.TrimSuffix(strings.TrimPrefix(prefix, credentialPrefix), "-")
			if prefix != credentialPrefix+kind+"-" || len(validation.IsDNS1123Label(kind)) > 0 {
				return refuse(fmt.Sprintf("%s gives %s the prefix %q; a prefix is %s<kind>- with kind a DNS label", describe(inputCredentialAPIManagers), manager, prefix, credentialPrefix))
			}
			for existing, owner := range owners {
				if owner != manager && (strings.HasPrefix(existing, prefix) || strings.HasPrefix(prefix, existing)) {
					return refuse(fmt.Sprintf("%s gives %s the prefix %q, which overlaps %s's %q; each Secret name has one manager", describe(inputCredentialAPIManagers), manager, prefix, owner, existing))
				}
			}
			owners[prefix] = manager
		}
	}
	return nil
}

// serviceAccountUsername says whether s is system:serviceaccount:<namespace>:<name>.
func serviceAccountUsername(s string) bool {
	parts := strings.Split(s, ":")
	return len(parts) == 4 && parts[0] == "system" && parts[1] == "serviceaccount" &&
		len(validation.IsDNS1123Label(parts[2])) == 0 && len(validation.IsDNS1123Subdomain(parts[3])) == 0
}
