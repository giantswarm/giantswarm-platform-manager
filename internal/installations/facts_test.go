package installations

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// Every fact on record reaches a definition only where its schema names it
// under installation: the agent-platform definition takes the record's chart
// line and muster client id and not the registry's region; the portal takes
// region, pipeline and the agent-platform capability's enabled state and not
// the chart line. The agent-platform definition takes the registry's
// management-clusters repository, which its commit mode of the
// organizations commits to. The names of the enabled states are the
// definitions' in lowerCamelCase.
// agentPlatformFact is the fact key of the agent-platform capability: on record for the installation.
const agentPlatformFact = "agentPlatform"

func TestFactsPerDefinition(t *testing.T) {
	r := Report{Installation: Installation{Name: fixtureInstallation, Region: "example-region-1", Pipeline: "stable", Hub: true,
		Repositories: Repositories{Configs: "acme/acme-configs", ManagementClusters: "acme/acme-gitops"}},
		Record:       &Record{Name: fixtureInstallation, BaseDomain: "maple.acme.example.test", Customer: "acme", Provider: "capz", ChartLine: "4", MusterClientID: "muster-maple", DexAppVersion: pinnedDexApp, ManageTeleportApps: true},
		Capabilities: []CapabilityState{{Name: AgentPlatform, Enabled: true}, {Name: CustomerPortal, Enabled: false}}}
	all := r.Facts()
	if all[agentPlatformFact] != true || all["customerPortal"] != false || all["region"] != "example-region-1" || all["chartLine"] != "4" || all["hub"] != true || all["test"] != false {
		t.Fatalf("all facts: %v", all)
	}
	// Every definition takes these; each adds its own.
	common := []string{agentPlatformFact, "baseDomain", "customer", "name"}
	facts := func(own ...string) []string {
		return slices.Sorted(slices.Values(append(slices.Clone(common), own...)))
	}
	want := map[string][]string{
		AgentPlatform:     facts("chartLine", "dexAppVersion", "hub", "manageTeleportApps", "musterClientId", "podCertificateRequest", "portalClientSecret", "private", "provider", "repositories"),
		CustomerPortal:    facts("pipeline", "provider", "region", "test"),
		ClusterMCPServers: facts("dexAppVersion", "manageTeleportApps", "private"),
	}
	for _, c := range Capabilities() {
		facts, err := c.Facts(all)
		if err != nil {
			t.Fatal(err)
		}
		got := slices.Sorted(maps.Keys(facts))
		if !slices.Equal(got, want[c.Name]) {
			t.Errorf("%s: facts %v, want %v", c.Name, got, want[c.Name])
		}
		if c.Name == AgentPlatform && !reflect.DeepEqual(facts["repositories"], map[string]any{"managementClusters": "acme/acme-gitops"}) {
			t.Errorf("%s: repositories %v, want the registry's management-clusters repository alone", c.Name, facts["repositories"])
		}
	}
	if factKey("agent-platform") != agentPlatformFact || factKey("customer-portal") != "customerPortal" || factKey("x") != "x" {
		t.Errorf("factKey: %q %q", factKey("agent-platform"), factKey("customer-portal"))
	}
}

// A fact the schema shapes as an object reaches a definition pruned to the
// properties the schema names, at every depth: the cluster-mcp-servers
// definition takes the federation's hubs, the registry's hub and the
// connectors and nothing else of it (not the targets), the agent-platform
// definition the whole federation.
func TestFactsPruneObjectsBySchema(t *testing.T) {
	r := Report{Installation: Installation{Name: fixtureInstallation}, Record: &Record{Name: fixtureInstallation, BaseDomain: "maple.acme.example.test", Customer: fixtureCustomer},
		Federation: &Federation{Hubs: []string{fixtureHub}, RegistryHub: fixtureHub, Targets: []FederatedTarget{}, Connectors: []render.HubConnector{{Hub: fixtureHub, Customer: fixtureFleet, BaseDomain: aspenDomain, First: true}}}}
	all := r.Facts()
	servers, _ := FindCapability(ClusterMCPServers)
	facts, err := servers.Facts(all)
	if err != nil {
		t.Fatal(err)
	}
	fed, _ := facts["federation"].(map[string]any)
	conns, _ := fed["connectors"].([]any)
	hubs, _ := fed["hubs"].([]any)
	if len(fed) != 3 || len(conns) != 1 || len(hubs) != 1 || hubs[0] != fixtureHub || fed["registryHub"] != fixtureHub {
		t.Fatalf("cluster-mcp-servers takes the hubs, the registry's hub and the connectors alone: %v", facts["federation"])
	}
	if entry, _ := conns[0].(map[string]any); entry["hub"] != fixtureHub || entry["customer"] != fixtureFleet || entry["baseDomain"] != aspenDomain || entry["first"] != true {
		t.Errorf("the connector's facts: %v", conns[0])
	}
	platform, _ := FindCapability(AgentPlatform)
	if facts, err = platform.Facts(all); err != nil {
		t.Fatal(err)
	}
	fed, _ = facts["federation"].(map[string]any)
	if fed["hubs"] == nil || fed["registryHub"] != fixtureHub || fed["targets"] == nil || fed["connectors"] == nil {
		t.Errorf("agent-platform takes the whole federation: %v", facts["federation"])
	}
}
