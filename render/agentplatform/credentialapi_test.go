package agentplatform

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const (
	keyCredentialAPI = "credentialApi" //nolint:gosec // an input's key, no credential
	keyManagers      = "managers"
	modelManagerSA   = "system:serviceaccount:model-manager:model-manager"
	modelPrefix      = "tenant-credential-model-"
)

// credentialAPIInput is the credential-api shape's input with mutate applied.
func credentialAPIInput(t *testing.T, mutate func(m map[string]any)) map[string]any {
	t.Helper()
	input, _ := loadInput(t, shapeCredentialAPI)
	mutate(input)
	return input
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
		{"stable releases only", func(m map[string]any) { delete(m["installation"].(map[string]any), "collectionsStage") }, "release candidate"},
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
		refs := values.Components.Valkey.ValuesFromRefs
		secrets := result.Files[render.Repository("giantswarm/giantswarm-management-clusters")]
		dir := "management-clusters/quartz/extras/agent-platform/secrets/"
		valkeySecret, hasSecret := secrets[dir+credentialAPIValkeySecret+".yaml"]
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
		if !hasSecret || !strings.Contains(string(valkeySecret.Content), "namespace: "+fluxNamespace) || !strings.Contains(string(valkeySecret.Content), "password: "+placeholder) {
			t.Fatalf("credential-api's Valkey Secret:\n%s", valkeySecret.Content)
		}
		if strings.Contains(string(secrets[dir+musterValkeySecret+".yaml"].Content), "credential-api") {
			t.Fatalf("muster's Valkey Secret carries credential-api's password:\n%s", secrets[dir+musterValkeySecret+".yaml"].Content)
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
