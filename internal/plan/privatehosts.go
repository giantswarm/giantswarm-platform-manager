package plan

import (
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render/agentplatform"
)

// ListPrivateHosts is muster's list of the hosts its outbound guard lets a
// connector reach on a private address, by the key path the plan names it
// under in Kept. The render's entries are platformPublicNamespace.privateHosts',
// each for public-agents alone; every other entry on record — a plain
// hostname, which holds for every namespace muster guards, or an entry for
// another namespace — is the installation's own and stays.
const ListPrivateHosts = "muster.muster.outbound.privateHosts"

// keepPrivateHosts appends to the render's list of muster's private hosts
// every entry of the record's that platformPublicNamespace.privateHosts does
// not own (agentplatform.PublicAgentsPrivateHost), after the render's, in the
// record's order and as it is on record, each recorded under
// ListPrivateHosts by its host. An entry the input owns is the input's: it
// reads back into the input, and one the render lacks was typed away. Where
// the render lacks the list — the input empty — the list is created for the
// kept entries alone, so typing the input empty takes out its own entries and
// nothing else. A record whose list is no sequence, or a render whose path
// meets no mapping or holds no sequence, keeps nothing.
func keepPrivateHosts(ren, cur *yaml.Node, kept *[]Kept) {
	keys := strings.Split(ListPrivateHosts, ".")
	onRecord := at(cur, keys...)
	if onRecord == nil || onRecord.Kind != yaml.SequenceNode {
		return
	}
	var theirs []*yaml.Node
	for _, item := range onRecord.Content {
		var v any
		if err := item.Decode(&v); err != nil {
			continue
		}
		if _, owned := agentplatform.PublicAgentsPrivateHost(v); !owned {
			theirs = append(theirs, item)
		}
	}
	if len(theirs) == 0 {
		return
	}
	list := at(ren, keys...)
	if list == nil {
		parent := mappingAt(ren, cur, keys[:len(keys)-1])
		if parent == nil {
			return
		}
		above := at(cur, keys[:len(keys)-1]...)
		list = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		insert(parent, above, keyOf(above, keys[len(keys)-1]), list)
	} else if list.Kind != yaml.SequenceNode {
		return
	}
	for _, item := range theirs {
		list.Content = append(list.Content, item)
		*kept = append(*kept, Kept{List: ListPrivateHosts, Entry: privateHostOf(item)})
	}
	list.Style = 0
}

// privateHostOf is the host an entry of muster's private hosts names: a
// plain entry's value, an entry's host; empty for one without either.
func privateHostOf(item *yaml.Node) string {
	if item.Kind == yaml.ScalarNode {
		return item.Value
	}
	if host := entry(item, "host"); host != nil && host.Kind == yaml.ScalarNode {
		return host.Value
	}
	return ""
}
