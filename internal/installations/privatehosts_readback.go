package installations

import (
	"slices"

	"github.com/giantswarm/giantswarm-platform-manager/render/agentplatform"
)

// publicAgentsHosts are the hosts of the entries of the list v that
// platformPublicNamespace.privateHosts owns (an entry for public-agents
// alone), in order, each once, so the input reads back as the list it was
// typed as; false where v is no list.
func publicAgentsHosts(v any) ([]any, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	hosts := []any{}
	for _, entry := range list {
		if host, owned := agentplatform.PublicAgentsPrivateHost(entry); owned && !slices.Contains(hosts, any(host)) {
			hosts = append(hosts, host)
		}
	}
	return hosts, true
}
