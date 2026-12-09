package agentplatform

import (
	"fmt"
	"regexp"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// muster calls every MCPServer outside its own namespace through its
// outbound guard: https only, and no address that is not globally reachable,
// except the hosts its outbound.privateHosts lists. An entry there is a plain
// hostname, which holds for every namespace muster guards, or {host,
// namespaces}, which holds for those namespaces alone (giantswarm/muster#2093).
// The installation lists the hosts of its in-cluster connectors of
// public-agents through platformPublicNamespace.privateHosts, each rendered
// as an entry for public-agents alone, so a connector an organization admin
// writes in another namespace cannot reach them. Every other entry on record
// is the installation's own: the plan keeps it beside the render.

// inputPrivateHosts is the input, by its schema path.
const inputPrivateHosts = "platformPublicNamespace.privateHosts"

// The keys of an entry of muster's outbound.privateHosts scoped to
// namespaces.
const (
	privateHostKey           = "host"
	privateHostNamespacesKey = "namespaces"
)

// privateHostsMuster is the first muster that takes an entry of
// outbound.privateHosts scoped to namespaces: the 5 line's release of
// giantswarm/muster#2092 and #2093. No meta chart's own muster range starts
// there yet: the meta chart's default muster range rises only after a stable
// muster 5.75.0. So a versions.components.muster hold decides alone, and
// without one the input is refused. Slice 13b of giantswarm/giantswarm#39639
// renders muster's selector list from a muster floor of 5.75.0-0, so the hold
// an installation types for both is >=5.75.0-rc.1 <6.0.0-0.
const privateHostsMuster = "5.75.0-rc.1"

// privateHostName is a host the input takes, as its schema's items pattern
// has it: an exact hostname, one trailing dot allowed.
var privateHostName = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*\.?$`)

// PublicAgentsPrivateHost is the host of an entry of muster's
// outbound.privateHosts, decoded from YAML, that
// platformPublicNamespace.privateHosts owns: a host the input takes and
// namespaces [public-agents], nothing else, as the render writes it. A plain
// entry, which holds for every namespace muster guards, an entry for another
// namespace or for more than public-agents, and one whose host the input
// does not take (an IPv6 address written by hand) are none: the
// installation's own, so reading the record back never fails the schema.
func PublicAgentsPrivateHost(entry any) (string, bool) {
	m, ok := entry.(map[string]any)
	if !ok || len(m) != 2 {
		return "", false
	}
	host, _ := m[privateHostKey].(string)
	namespaces, _ := m[privateHostNamespacesKey].([]any)
	if !privateHostName.MatchString(host) || len(namespaces) != 1 || namespaces[0] != publicAgentsNamespace {
		return "", false
	}
	return host, true
}

// privateHostsValues is muster's outbound block: every host of the input as
// an entry for public-agents alone, in the input's order; nil without a
// host, and the key is not written.
func (in *Input) privateHostsValues() render.Map {
	hosts := in.PlatformPublicNamespace.PrivateHosts
	if len(hosts) == 0 {
		return nil
	}
	entries := make([]render.Map, 0, len(hosts))
	for _, h := range hosts {
		entries = append(entries, render.Map{e(privateHostKey, h), e(privateHostNamespacesKey, []string{publicAgentsNamespace})})
	}
	return render.Map{e("privateHosts", entries)}
}

// checkPrivateHosts refuses the hosts where public-agents does not exist
// (the organizations off) and where the installation does not hold muster at
// privateHostsMuster or later, each typed or read back from the record
// alike: muster's chart refuses an entry scoped to namespaces before that
// release. Refused here, nothing is committed.
func (in *Input) checkPrivateHosts() error {
	if len(in.PlatformPublicNamespace.PrivateHosts) == 0 {
		return nil
	}
	if !in.Organizations.Enabled {
		return refuse(fmt.Sprintf("%s lets the connectors of public-agents reach those hosts, and the organizations are off: public-agents exists only with the organizations; turn the organizations on first (%s: true), or type %s empty ([])", describe(inputPrivateHosts), inputOrganizationsEnabled, inputPrivateHosts))
	}
	if hold := in.Versions.Components[componentMuster]; !floorAtLeast(hold, privateHostsMuster) {
		held := "no meta chart's own muster range starts there yet, and versions.components.muster holds none"
		if hold != "" {
			held = "versions.components.muster holds it at " + hold
		}
		return refuse(fmt.Sprintf("%s needs muster %s or later, the first that takes an entry of outbound.privateHosts for some namespaces only, and %s; hold versions.components.muster at a floor of %s or later (>=%s <6.0.0-0)", describe(inputPrivateHosts), privateHostsMuster, held, privateHostsMuster, privateHostsMuster))
	}
	return nil
}
