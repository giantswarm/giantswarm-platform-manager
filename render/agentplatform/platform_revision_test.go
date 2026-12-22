package agentplatform

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// muster's credentials revision is one generated name held by exactly its
// OAuth credentials Secret, its Valkey Secret and the revision Secret in the
// Flux namespace, listed in the secrets kustomization, and the platform patch
// hands that Secret's key to the HelmRelease of every consumer of muster's
// credentials that runs (musterConsumers), at every value its chart reads it
// from, and to no other — the shape a rotation of muster's credentials rolls
// every workload that reads them on; a toggled consumer keeps its toggle
// beside its refs. A shape on the 3 line (no child valuesFrom in that meta
// chart) renders none of it: no half state either way. Every consumer that
// runs has its Deployment probed Available, on either line.
func TestMusterCredentialsRevision(t *testing.T) {
	with, without, gateway := 0, 0, 0
	for _, shape := range shapes {
		input, secrets := loadInput(t, shape)
		result, err := Render(input, secrets, render.ModeCommit)
		if err != nil {
			t.Fatal(err)
		}
		in, err := Parse(input)
		if err != nil {
			t.Fatal(err)
		}
		running := in.runningMusterConsumers()
		probed := map[string]bool{}
		for _, p := range result.Probes {
			if p.ID == platformWorkloadsDimension && p.Kind == render.Condition && p.Namespace == platformNamespace && p.Resource == kindDeployment &&
				p.Expect.Condition == "Available" && p.Expect.ConditionStatus == conditionTrue {
				probed["Deployment "+p.Name] = true
			}
			if p.ID == platformWorkloadsDimension && p.Kind == render.PodsRunning && p.Namespace == platformNamespace && p.Resource == "Pod" {
				probed["Pods "+p.Name] = true
			}
		}
		for _, c := range running {
			want := "Deployment " + c.deployment
			if c.pods != "" {
				want = "Pods " + c.pods
			}
			if !probed[want] {
				t.Errorf("%s: %s runs, but no %s probe reads %s in %s", shape, c.component, platformWorkloadsDimension, want, platformNamespace)
			}
			delete(probed, want)
		}
		if len(probed) > 0 {
			t.Errorf("%s: %s probes workloads no running consumer has: %v", shape, platformWorkloadsDimension, probed)
		}
		installation, _ := input["installation"].(map[string]any)["name"].(string)
		name := installation + "-muster-credentials-revision"
		var held []string
		var patch, secretsKustomization []byte
		for _, files := range result.Files {
			for path, f := range files {
				if strings.HasSuffix(path, "/apps/agent-platform/configmap-values.yaml.patch") {
					patch = f.Content
				}
				if strings.HasSuffix(path, "/extras/agent-platform/secrets/kustomization.yaml") {
					secretsKustomization = f.Content
				}
				for _, g := range f.Generated {
					if g.Name == name {
						if g.Kind != render.Alphanumeric || g.Length != revisionLength {
							t.Errorf("%s: %s: %s is %s/%d, want %s/%d", shape, path, name, g.Kind, g.Length, render.Alphanumeric, revisionLength)
						}
						held = append(held, path[strings.LastIndex(path, "/")+1:])
					}
				}
			}
		}
		slices.Sort(held)
		listed := strings.Contains(string(secretsKustomization), "- "+musterRevisionSecret+".yaml\n")
		refs := strings.Contains(string(patch), "valuesFromRefs")
		if len(held) == 0 {
			if refs || listed {
				t.Errorf("%s: no revision held, yet the patch carries valuesFromRefs (%v) or the kustomization lists the Secret (%v)", shape, refs, listed)
			}
			without++
			continue
		}
		with++
		if want := []string{musterRevisionSecret + ".yaml", musterOAuthSecret + ".yaml", valkeySecret + ".yaml"}; !slices.Equal(held, want) {
			t.Errorf("%s: %s is held by %v, want %v", shape, name, held, want)
		}
		if !listed {
			t.Errorf("%s: the secrets kustomization does not list %s.yaml", shape, musterRevisionSecret)
		}
		// A component named twice in the patch fails the decoding.
		var doc struct {
			Components map[string]struct {
				Enabled        *bool               `yaml:"enabled"`
				ValuesFromRefs []map[string]string `yaml:"valuesFromRefs"`
			} `yaml:"components"`
		}
		if err := yaml.Unmarshal(patch, &doc); err != nil {
			t.Fatalf("%s: the platform patch: %v", shape, err)
		}
		want := map[string][]string{}
		for _, c := range running {
			want[c.component] = c.revision
		}
		for component, body := range doc.Components {
			if component == componentKagent {
				continue // kagent's own revision (TestKagentCredentialsRevision)
			}
			if component == componentCredentialAPI {
				continue // credential-api's own revision (TestCredentialAPICredentialsRevision)
			}
			paths, consumer := want[component]
			if !consumer {
				if body.ValuesFromRefs != nil {
					t.Errorf("%s: components.%s carries valuesFromRefs, but no running consumer of muster's credentials is its", shape, component)
				}
				continue
			}
			delete(want, component)
			var got []string
			for _, ref := range body.ValuesFromRefs {
				if component == componentValkey && ref["name"] == credentialAPIValkeySecret {
					continue // credential-api's Valkey password (TestCredentialAPIValkeyUser)
				}
				if ref["name"] == managerValkeySecret(componentSkillManager) && (component == componentValkey || component == componentSkillManager) {
					continue
				}
				if ref["name"] == managerValkeySecret(componentKlausGateway) && (component == componentValkey || component == componentKlausGateway) {
					continue // klaus-gateway's Valkey user (TestKlausGatewayValkeyUser)
				}
				if ref["name"] == managerValkeySecret(componentMuster) && (component == componentValkey || component == componentMuster) {
					continue // muster's Valkey user (TestMusterValkeyUser)
				}
				if ref["kind"] != "Secret" || ref["name"] != musterRevisionSecret || ref["valuesKey"] != revisionKey {
					t.Errorf("%s: components.%s.valuesFromRefs entry %v", shape, component, ref)
				}
				got = append(got, ref["targetPath"])
			}
			if !slices.Equal(got, paths) {
				t.Errorf("%s: components.%s reads the revision into %v, want %v", shape, component, got, paths)
			}
			toggled := component == componentKlausGateway || component == componentAgentManager || component == componentClusterManager
			if toggled && (body.Enabled == nil || !*body.Enabled) {
				t.Errorf("%s: components.%s carries the revision but lost its toggle (enabled: %v)", shape, component, body.Enabled)
			}
			if component == componentKlausGateway {
				gateway++
			}
		}
		for component := range want {
			t.Errorf("%s: %s runs and reads muster's credentials, but the patch hands its HelmRelease no revision (components.%s.valuesFromRefs)", shape, component, component)
		}
	}
	if with == 0 || without == 0 || gateway == 0 {
		t.Errorf("the shapes cover %d with the revision (the 4 line), %d without (the 3 line) and %d with the chat gateway's; want each", with, without, gateway)
	}
}

// TestKagentCredentialsRevision holds kagent's credentials revision to its
// shape on every shape that runs kagent: on the 4 line the revision is held by
// its Secret in the Flux namespace and by the oauth2-proxy's credentials
// Secret, Flux watches it, the kagent HelmRelease reads it into the
// oauth2-proxy's pod annotations, and a rotation of the client or the cookie
// secret draws it; on the 3 line none of it is rendered.
func TestKagentCredentialsRevision(t *testing.T) {
	with, without := 0, 0
	for _, shape := range shapes {
		input, secrets := loadInput(t, shape)
		in, err := Parse(input)
		if err != nil {
			t.Fatal(err)
		}
		if !in.kagent() {
			continue
		}
		result, err := Render(input, secrets, render.ModeCommit)
		if err != nil {
			t.Fatal(err)
		}
		name := in.generatedName(kagentRevisionSecret)
		var held []string
		var patch, extras []byte
		for _, files := range result.Files {
			for path, f := range files {
				if strings.HasSuffix(path, "/apps/agent-platform/configmap-values.yaml.patch") {
					patch = f.Content
				}
				if strings.HasSuffix(path, "/extras/agent-platform/kustomization.yaml") {
					extras = f.Content
				}
				for _, g := range f.Generated {
					if g.Name == name {
						held = append(held, path[strings.LastIndex(path, "/")+1:])
					}
				}
			}
		}
		slices.Sort(held)
		var doc struct {
			Components map[string]struct {
				Enabled        *bool               `yaml:"enabled"`
				ValuesFromRefs []map[string]string `yaml:"valuesFromRefs"`
			} `yaml:"components"`
		}
		if err := yaml.Unmarshal(patch, &doc); err != nil {
			t.Fatalf("%s: the platform patch: %v", shape, err)
		}
		kagent := doc.Components[componentKagent]
		if !in.musterRevision() {
			without++
			if len(held) > 0 || kagent.ValuesFromRefs != nil {
				t.Errorf("%s: the 3 line holds kagent's revision in %v and hands it to the kagent HelmRelease (%v)", shape, held, kagent.ValuesFromRefs)
			}
			continue
		}
		with++
		if want := []string{kagentRevisionSecret + ".yaml", kagentOAuth2ProxySecret + ".yaml"}; !slices.Equal(held, want) {
			t.Errorf("%s: %s is held by %v, want %v", shape, name, held, want)
		}
		want := []map[string]string{{"kind": kindSecret, "name": kagentRevisionSecret, "valuesKey": revisionKey, "targetPath": kagentRevisionAnnotation}}
		if !slices.EqualFunc(kagent.ValuesFromRefs, want, maps.Equal) {
			t.Errorf("%s: components.kagent.valuesFromRefs is %v, want %v", shape, kagent.ValuesFromRefs, want)
		}
		if kagent.Enabled == nil || !*kagent.Enabled {
			t.Errorf("%s: components.kagent carries the revision but lost its toggle (enabled: %v)", shape, kagent.Enabled)
		}
		if !strings.Contains(string(extras), "name: "+kagentRevisionSecret+"\n        labels:\n          "+render.WatchLabel+": Enabled") {
			t.Errorf("%s: the extras kustomization does not mark %s for Flux to watch:\n%s", shape, kagentRevisionSecret, extras)
		}
		for _, value := range []string{"kagent-dex-client-secret", "kagent-cookie-secret"} {
			if got := result.Revisions[in.generatedName(value)]; got != name {
				t.Errorf("%s: a rotation of %s draws revision %q, want %q", shape, value, got, name)
			}
		}
	}
	if with == 0 || without == 0 {
		t.Errorf("the kagent shapes cover %d with the revision (the 4 line) and %d without (the 3 line); want each", with, without)
	}
}
