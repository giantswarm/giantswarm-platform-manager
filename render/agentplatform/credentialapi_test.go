package agentplatform

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const (
	keyCredentialAPI = "credentialApi" //nolint:gosec // an input's key, no credential
	keyManagers      = "managers"
	modelManagerSA   = "system:serviceaccount:model-manager:model-manager"
	modelPrefix      = "tenant-credential-model-"
	keyClaimMappings = "apiServerClaimMappings"
)

// credentialAPIInput is the credential-api shape's input with mutate applied.
func credentialAPIInput(t *testing.T, mutate func(m map[string]any)) map[string]any {
	t.Helper()
	input, _ := loadInput(t, shapeCredentialAPI)
	mutate(input)
	return input
}

func TestCredentialAPICommitRecipients(t *testing.T) {
	identity, err := age.GenerateX25519Identity() //nolint:staticcheck // The chart accepts X25519 recipients.
	if err != nil {
		t.Fatal(err)
	}
	want := []string{identity.Recipient().String()}
	input := credentialAPIInput(t, func(values map[string]any) {
		values[keyCredentialAPI].(map[string]any)["commit"] = map[string]any{"recipients": want}
	})
	result, err := Render(input, nil, render.ModeCommit)
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		CredentialAPI struct {
			Commit struct {
				Recipients []string `yaml:"recipients"`
			} `yaml:"commit"`
		} `yaml:"credential-api"`
	}
	files := result.Files[render.Repository("giantswarm/giantswarm-configs")]
	if err := yaml.Unmarshal(files["installations/quartz/apps/agent-platform/configmap-values.yaml.patch"].Content, &values); err != nil {
		t.Fatal(err)
	}
	if got := values.CredentialAPI.Commit.Recipients; !slices.Equal(got, want) {
		t.Fatalf("credential-api commit recipients: got %d, want the approved recipient", len(got))
	}
	input["versions"] = map[string]any{keyChart: "~4.188.0"}
	if _, err := Render(input, nil, render.ModeCommit); !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), credentialAPICommitChart) {
		t.Fatalf("got %v, want the credential-api commit chart floor", err)
	}
}

// TestCredentialAPIRefusals refuses credential-api where the installation
// cannot run it and a managers list credential-api itself refuses at start.
func TestCredentialAPIRefusals(t *testing.T) {
	managers := func(m map[string]any) map[string]any { return m[keyCredentialAPI].(map[string]any) }
	cases := []struct {
		name   string
		mutate func(m map[string]any)
		names  string
	}{
		{"managers without the switch", func(m map[string]any) { managers(m)[keyEnabled] = false }, inputCredentialAPI},
		{"a chart hold below the release", func(m map[string]any) { m["versions"] = map[string]any{"chart": "~4.186.0"} }, credentialAPIChart},
		{"an audit log with Secret values", func(m map[string]any) { m["installation"].(map[string]any)["auditsSecretValues"] = true }, "auditPolicy.extraRules"},
		{"claim mappings that are not known", func(m map[string]any) {
			m["installation"].(map[string]any)["apiServerClaimMappingsError"] = "no issuer"
		}, "global.controlPlane.oidc"},
		{"a user that is no ServiceAccount", func(m map[string]any) {
			managers(m)[keyManagers] = map[string]any{"system:serviceaccount:model-manager": []any{modelPrefix}}
		}, "system:serviceaccount:model-manager"},
		{"a prefix of another shape", func(m map[string]any) {
			managers(m)[keyManagers] = map[string]any{modelManagerSA: []any{"tenant-credential-Model-"}}
		}, "tenant-credential-Model-"},
		{"overlapping prefixes", func(m map[string]any) {
			managers(m)[keyManagers] = map[string]any{
				modelManagerSA: []any{modelPrefix},
				"system:serviceaccount:agent-manager:agent-manager": []any{modelPrefix},
			}
		}, "overlaps"},
	}
	t.Run("the 3 line", func(t *testing.T) {
		input, secrets := loadInput(t, shapePublicCustomer)
		input[keyCredentialAPI] = map[string]any{keyEnabled: true}
		_, err := Render(input, secrets, render.ModeCommit)
		if !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), "the 4 chart line") {
			t.Fatalf("got %v, want the 4 chart line's refusal", err)
		}
	})
	t.Run("stable releases only render it", func(t *testing.T) {
		input := credentialAPIInput(t, func(m map[string]any) { delete(m["installation"].(map[string]any), "collectionsStage") })
		if _, err := Render(input, nil, render.ModeCommit); err != nil {
			t.Fatalf("got %v, want credential-api rendered from the stable %s", err, credentialAPIChart)
		}
	})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Render(credentialAPIInput(t, c.mutate), nil, render.ModeCommit)
			if !errors.Is(err, ErrInput) {
				t.Fatalf("got %v, want %v", err, ErrInput)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Fatalf("%q does not name %q", err, c.names)
			}
		})
	}
}

// TestCredentialAPIValkeyUser renders credential-api's Valkey user with its
// own key prefix and the four commands its session store issues, and no
// password in the values: the Valkey HelmRelease reads it from its own
// Secret, after the credentials revision, and the URL credential-api reads
// carries the same value. muster's Valkey Secret stays as it is. Without
// credential-api only the default user.
func TestCredentialAPIValkeyUser(t *testing.T) {
	for _, on := range []bool{true, false} {
		input := credentialAPIInput(t, func(m map[string]any) {
			if !on {
				delete(m, keyCredentialAPI)
			}
		})
		result, err := Render(input, nil, render.ModeCommit)
		if err != nil {
			t.Fatal(err)
		}
		type ref struct {
			Kind       string `yaml:"kind"`
			Name       string `yaml:"name"`
			ValuesKey  string `yaml:"valuesKey"`
			TargetPath string `yaml:"targetPath"`
		}
		var values struct {
			Components struct {
				Valkey struct {
					ValuesFromRefs []ref `yaml:"valuesFromRefs"`
				} `yaml:"valkey"`
			} `yaml:"components"`
			Valkey struct {
				Valkey struct {
					Auth struct {
						ACLUsers map[string]map[string]string `yaml:"aclUsers"`
					} `yaml:"auth"`
				} `yaml:"valkey"`
			} `yaml:"valkey"`
		}
		files := result.Files[render.Repository("giantswarm/giantswarm-configs")]
		if err := yaml.Unmarshal(files["installations/quartz/apps/agent-platform/configmap-values.yaml.patch"].Content, &values); err != nil {
			t.Fatal(err)
		}
		user, ok := values.Valkey.Valkey.Auth.ACLUsers[credentialAPIValkeyUser]
		refs := slices.DeleteFunc(values.Components.Valkey.ValuesFromRefs, func(r ref) bool {
			return r.Name == managerValkeySecret(componentSkillManager) || r.Name == managerValkeySecret(componentMuster)
		})
		secrets := result.Files[render.Repository("giantswarm/giantswarm-management-clusters")]
		dir := "management-clusters/quartz/extras/agent-platform/secrets/"
		apiValkeySecret, hasSecret := secrets[dir+credentialAPIValkeySecret+".yaml"]
		if !on {
			if ok || hasSecret || len(refs) != 1 {
				t.Fatalf("credential-api off: user %v, Secret %t, refs %+v", user, hasSecret, refs)
			}
			continue
		}
		if !reflect.DeepEqual(user, map[string]string{"permissions": "resetchannels -@all ~credential-api:* +get +set +getdel +del"}) {
			t.Fatalf("Valkey user %v", user)
		}
		want := ref{Kind: kindSecret, Name: credentialAPIValkeySecret, ValuesKey: "password", TargetPath: "valkey.auth.aclUsers.credential-api.password"}
		if len(refs) != 2 || refs[0].Name != musterRevisionSecret || refs[1] != want {
			t.Fatalf("Valkey valuesFromRefs %+v", refs)
		}
		placeholder := render.Placeholder("quartz-credential-api-valkey-password")
		if !hasSecret || !strings.Contains(string(apiValkeySecret.Content), "namespace: "+fluxNamespace) || !strings.Contains(string(apiValkeySecret.Content), "password: "+placeholder) {
			t.Fatalf("credential-api's Valkey Secret:\n%s", apiValkeySecret.Content)
		}
		if strings.Contains(string(secrets[dir+valkeySecret+".yaml"].Content), "credential-api") {
			t.Fatalf("the platform Valkey's Secret carries credential-api's password:\n%s", secrets[dir+valkeySecret+".yaml"].Content)
		}
		own := secrets[dir+componentCredentialAPI+".yaml"]
		if !strings.Contains(string(own.Content), "valkey-url: redis://credential-api:"+placeholder+"@muster-valkey.agent-platform.svc:6379") {
			t.Fatalf("credential-api's Secret lacks the Valkey URL with its user:\n%s", own.Content)
		}
		kustomization := string(secrets["management-clusters/quartz/extras/agent-platform/kustomization.yaml"].Content)
		if !strings.Contains(kustomization, "name: "+credentialAPIValkeySecret) {
			t.Fatalf("the kustomization does not have Flux watch %s:\n%s", credentialAPIValkeySecret, kustomization)
		}
	}
}

// TestCredentialAPICredentialsRevision holds credential-api's credentials
// revision in its Secret and in the revision Secret in the Flux namespace,
// which Flux watches and the credential-api HelmRelease reads into a pod
// annotation, so a rotation of any of its values rolls the pods: they read
// client-secret and session-key once, at start.
func TestCredentialAPICredentialsRevision(t *testing.T) {
	input, _ := loadInput(t, shapeCredentialAPI)
	in, err := Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Render(input, nil, render.ModeCommit)
	if err != nil {
		t.Fatal(err)
	}
	name := in.generatedName(credentialAPIRevisionSecret)
	var held []string
	for _, files := range result.Files {
		for path, f := range files {
			for _, g := range f.Generated {
				if g.Name == name {
					held = append(held, path[strings.LastIndex(path, "/")+1:])
				}
			}
		}
	}
	slices.Sort(held)
	if want := []string{credentialAPIRevisionSecret + ".yaml", componentCredentialAPI + ".yaml"}; !slices.Equal(held, want) {
		t.Fatalf("%s is held by %v, want %v", name, held, want)
	}
	secrets := result.Files[render.Repository("giantswarm/giantswarm-management-clusters")]
	revisionSecret := string(secrets["management-clusters/quartz/extras/agent-platform/secrets/"+credentialAPIRevisionSecret+".yaml"].Content)
	if !strings.Contains(revisionSecret, "namespace: "+fluxNamespace) {
		t.Fatalf("the revision Secret is not in %s:\n%s", fluxNamespace, revisionSecret)
	}
	var doc struct {
		Components map[string]struct {
			Enabled        *bool               `yaml:"enabled"`
			ValuesFromRefs []map[string]string `yaml:"valuesFromRefs"`
		} `yaml:"components"`
	}
	files := result.Files[render.Repository("giantswarm/giantswarm-configs")]
	if err := yaml.Unmarshal(files["installations/quartz/apps/agent-platform/configmap-values.yaml.patch"].Content, &doc); err != nil {
		t.Fatal(err)
	}
	component := doc.Components[componentCredentialAPI]
	want := []map[string]string{{fieldKind: kindSecret, fieldName: credentialAPIRevisionSecret, "valuesKey": revisionKey, "targetPath": "podAnnotations.credential-api-credentials-revision"}}
	if !slices.EqualFunc(component.ValuesFromRefs, want, maps.Equal) {
		t.Fatalf("components.credential-api.valuesFromRefs is %v, want %v", component.ValuesFromRefs, want)
	}
	if component.Enabled == nil || !*component.Enabled {
		t.Fatalf("components.credential-api carries the revision but lost its toggle (enabled: %v)", component.Enabled)
	}
	kustomization := string(secrets["management-clusters/quartz/extras/agent-platform/kustomization.yaml"].Content)
	if !strings.Contains(kustomization, "name: "+credentialAPIRevisionSecret+"\n        labels:\n          "+render.WatchLabel+": Enabled") {
		t.Fatalf("the extras kustomization does not mark %s for Flux to watch:\n%s", credentialAPIRevisionSecret, kustomization)
	}
	for _, value := range []string{"credential-api-dex-client-secret", "credential-api-session-key", "credential-api-valkey-password"} {
		if got := result.Revisions[in.generatedName(value)]; got != name {
			t.Errorf("a rotation of %s draws revision %q, want %q", value, got, name)
		}
	}
}

// TestCredentialAPIPeer trusts credential-api's client as a peer of
// dex-k8s-authenticator only where the installation may run credential-api
// below 0.10.0, whose sign-in asks for the person's Kubernetes token, and
// declares the peer the definition's on every render.
func TestCredentialAPIPeer(t *testing.T) {
	stableOnly := func(m map[string]any) { delete(m["installation"].(map[string]any), "collectionsStage") }
	cases := []struct {
		name   string
		mutate func(m map[string]any)
		peer   bool
	}{
		{"release candidates without a hold", func(map[string]any) {}, false},
		{"stable releases only without a hold", stableOnly, false},
		{"a chart hold below the first chart with 0.10", func(m map[string]any) { m["versions"] = map[string]any{keyChart: "4.208.0-rc.9"} }, true},
		{"a chart hold at the first chart with 0.10", func(m map[string]any) { m["versions"] = map[string]any{keyChart: "4.208.0-rc.20"} }, false},
		{"a chart hold above it", func(m map[string]any) { m["versions"] = map[string]any{keyChart: "4.208.0-rc.22"} }, false},
		{"a chart range whose floor is below it", func(m map[string]any) { m["versions"] = map[string]any{keyChart: ">=4.200.0 <5.0.0"} }, true},
		{"a credential-api hold below 0.10.0 on a chart with 0.10", func(m map[string]any) {
			m["versions"] = map[string]any{keyChart: "4.208.0-rc.22", keyComponents: map[string]any{componentCredentialAPI: ">=0.9.0 <0.10.0"}} //nolint:gosec // a version range, no credential
		}, true},
		{"a credential-api hold at 0.10.0 on stable releases only", func(m map[string]any) {
			stableOnly(m)
			m["versions"] = map[string]any{keyComponents: map[string]any{componentCredentialAPI: ">=0.10.0 <0.11.0"}} //nolint:gosec // a version range, no credential
		}, false},
		{"credential-api off", func(m map[string]any) { delete(m, keyCredentialAPI) }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			result, err := Render(credentialAPIInput(t, c.mutate), nil, render.ModeCommit)
			require.NoError(t, err)
			dex := result.Files[render.Repository("giantswarm/giantswarm-configs")]["installations/quartz/apps/dex-app/configmap-values.yaml.patch"]
			var patch struct {
				OIDC struct {
					StaticClients struct {
						Authenticator struct {
							TrustedPeers []string `yaml:"trustedPeers"`
						} `yaml:"dexK8SAuthenticator"`
					} `yaml:"staticClients"`
				} `yaml:"oidc"`
			}
			require.NoError(t, yaml.Unmarshal(dex.Content, &patch))
			require.Equal(t, c.peer, slices.Contains(patch.OIDC.StaticClients.Authenticator.TrustedPeers, componentCredentialAPI))
			require.Equal(t, []string{componentCredentialAPI}, dex.OwnedPeers)
		})
	}
}

// usernameFrom is an API server's claim mapping with usernames from claim.
func usernameFrom(claim string) map[string]any {
	return ClaimMappings{Username: PrefixedClaim{Claim: claim}, Groups: PrefixedClaim{Claim: "groups"}}.Input()
}

// TestCredentialAPIClaimMappings renders the API server's mapping on record
// where credential-api impersonates people, and leaves the key out where an
// older chart may refuse it or the record does not say.
func TestCredentialAPIClaimMappings(t *testing.T) {
	recorded := &ClaimMappings{Username: PrefixedClaim{Claim: "email", Prefix: "oidc:"}, Groups: PrefixedClaim{Claim: "groups", Prefix: "oidc:"}}
	cases := []struct {
		name   string
		mutate func(m map[string]any)
		want   *ClaimMappings
	}{
		{"on record", func(map[string]any) {}, recorded},
		{"not on record", func(m map[string]any) { delete(m["installation"].(map[string]any), keyClaimMappings) }, nil},
		{"a credential-api hold below 0.10.0", func(m map[string]any) {
			m["installation"].(map[string]any)["apiServerClaimMappingsError"] = "no issuer"
			m["versions"] = map[string]any{keyComponents: map[string]any{componentCredentialAPI: ">=0.9.0 <0.10.0"}} //nolint:gosec // a version range, no credential
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			result, err := Render(credentialAPIInput(t, func(m map[string]any) {
				m["installation"].(map[string]any)[keyClaimMappings] = recorded.Input()
				c.mutate(m)
			}), nil, render.ModeCommit)
			require.NoError(t, err)
			var values struct {
				CredentialAPI struct {
					ClaimMappings *ClaimMappings `yaml:"claimMappings"`
				} `yaml:"credential-api"`
			}
			patch := result.Files[render.Repository("giantswarm/giantswarm-configs")]["installations/quartz/apps/agent-platform/configmap-values.yaml.patch"]
			require.NoError(t, yaml.Unmarshal(patch.Content, &values))
			require.Equal(t, c.want, values.CredentialAPI.ClaimMappings)
		})
	}
}
