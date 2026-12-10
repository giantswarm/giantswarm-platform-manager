package plan

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	pagerdutyPrivateHost = "pagerduty.tools.svc.cluster.local"
	vaultPrivateHost     = "vault.tools.svc.cluster.local"
	grafanaPrivateHost   = "grafana.tools.svc.cluster.local"
	vaultComment         = "# the vault, for every namespace"
)

// renderedOutbound is the platform patch's muster block where
// platformPublicNamespace.privateHosts holds pagerduty.
const renderedOutbound = `muster:
  muster:
    outbound:
      privateHosts:
        - host: pagerduty.tools.svc.cluster.local
          namespaces:
            - public-agents
    oauth:
      server:
        existingSecret: muster-oauth
`

// renderedWithoutOutbound is the same block where the input is empty.
const renderedWithoutOutbound = `muster:
  muster:
    oauth:
      server:
        existingSecret: muster-oauth
`

// recordOutbound is the record's list: a host of public-agents the input no
// longer holds, a plain host for every namespace, and a host for another
// namespace.
const recordOutbound = `muster:
  muster:
    outbound:
      privateHosts:
        - {host: jira.tools.svc.cluster.local, namespaces: [public-agents]}
        ` + vaultComment + `
        - vault.tools.svc.cluster.local
        - {host: grafana.tools.svc.cluster.local, namespaces: [tools]}
    oauth:
      server: {}
`

// privateHostsOf is the list of muster's private hosts in the platform patch
// content.
func privateHostsOf(t *testing.T, content []byte) any {
	t.Helper()
	var doc struct {
		Muster struct {
			Muster struct {
				Outbound map[string]any `yaml:"outbound"`
			} `yaml:"muster"`
		} `yaml:"muster"`
	}
	if err := yaml.Unmarshal(content, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Muster.Muster.Outbound["privateHosts"]
}

// Every entry of muster's private hosts on record that the input does not
// own — a plain host, a host for another namespace — stays after the render's,
// its comment with it, and is named among the kept entries; an entry for
// public-agents alone is the input's, and one the render lacks goes. Where
// the input is empty, the list holds the installation's own entries alone.
func TestKeepAudiencesKeepsTheInstallationsOwnPrivateHosts(t *testing.T) {
	theirs := []any{vaultPrivateHost, map[string]any{"host": grafanaPrivateHost, "namespaces": []any{"tools"}}}
	for _, tc := range []struct {
		name     string
		rendered string
		want     []any
	}{
		{"after the render's", renderedOutbound, append([]any{map[string]any{"host": pagerdutyPrivateHost, "namespaces": []any{"public-agents"}}}, theirs...)},
		{"the input empty", renderedWithoutOutbound, theirs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, kept, err := keepAudiences([]byte(tc.rendered), []byte(recordOutbound))
			if err != nil {
				t.Fatal(err)
			}
			if want := []Kept{{List: ListPrivateHosts, Entry: vaultPrivateHost}, {List: ListPrivateHosts, Entry: grafanaPrivateHost}}; !slices.Equal(kept, want) {
				t.Errorf("kept %v, want %v", kept, want)
			}
			if hosts := privateHostsOf(t, got); !reflect.DeepEqual(hosts, any(tc.want)) {
				t.Errorf("private hosts %v, want %v:\n%s", hosts, tc.want, got)
			}
			if !strings.Contains(string(got), vaultComment) {
				t.Errorf("the kept entry lost its comment:\n%s", got)
			}
		})
	}
}

// With only the input's own entries on record and the input empty, the
// render stands as it is: the key is not written.
func TestKeepAudiencesWritesNoPrivateHostsOfTheInputAlone(t *testing.T) {
	current := "muster:\n  muster:\n    outbound:\n      privateHosts:\n        - {host: jira.tools.svc.cluster.local, namespaces: [public-agents]}\n"
	got, kept, err := keepAudiences([]byte(renderedWithoutOutbound), []byte(current))
	if err != nil || kept != nil || string(got) != renderedWithoutOutbound {
		t.Errorf("err %v, kept %v; content changed:\n%s", err, kept, got)
	}
}
