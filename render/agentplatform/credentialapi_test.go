package agentplatform

import (
	"errors"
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
// own key prefix and the four commands its session store issues, its
// password a key of muster's Valkey Secret, and the same value in the URL
// credential-api reads; without credential-api only the default user.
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
		var values struct {
			Valkey struct {
				Valkey struct {
					Auth struct {
						ACLUsers map[string]struct {
							Permissions string `yaml:"permissions"`
							PasswordKey string `yaml:"passwordKey"`
						} `yaml:"aclUsers"`
					} `yaml:"auth"`
				} `yaml:"valkey"`
			} `yaml:"valkey"`
		}
		files := result.Files[render.Repository("giantswarm/giantswarm-configs")]
		if err := yaml.Unmarshal(files["installations/quartz/apps/agent-platform/configmap-values.yaml.patch"].Content, &values); err != nil {
			t.Fatal(err)
		}
		users := values.Valkey.Valkey.Auth.ACLUsers
		user, ok := users[credentialAPIValkeyUser]
		if ok != on {
			t.Fatalf("credential-api on %t: Valkey user rendered %t", on, ok)
		}
		if !on {
			continue
		}
		if user.Permissions != "resetchannels -@all ~credential-api:* +get +set +getdel +del" || user.PasswordKey != credentialAPIValkeyPasswordKey {
			t.Fatalf("Valkey user %+v", user)
		}
		secrets := result.Files[render.Repository("giantswarm/giantswarm-management-clusters")]
		dir := "management-clusters/quartz/extras/agent-platform/secrets/"
		valkey := string(secrets[dir+musterValkeySecret+".yaml"].Content)
		placeholder := render.Placeholder("quartz-credential-api-valkey-password")
		if !strings.Contains(valkey, credentialAPIValkeyPasswordKey+": "+placeholder) {
			t.Fatalf("muster's Valkey Secret lacks credential-api's password:\n%s", valkey)
		}
		own := secrets[dir+componentCredentialAPI+".yaml"]
		if !strings.Contains(string(own.Content), "valkey-url: redis://credential-api:"+placeholder+"@muster-valkey.agent-platform.svc:6379") {
			t.Fatalf("credential-api's Secret lacks the Valkey URL with its user:\n%s", own.Content)
		}
		declared := false
		for _, g := range own.Generated {
			declared = declared || g.Name == "quartz-credential-api-valkey-password"
		}
		if !declared {
			t.Fatal("credential-api's Secret does not declare the Valkey password it embeds")
		}
	}
}
