package plan

import (
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// platformPatchFile ends the path of an installation's agent-platform
// configmap patch: the definition's file, whose audience lists the
// installation adds its own entries to.
const platformPatchFile = "/apps/agent-platform/configmap-values.yaml.patch"

// The audience lists the installation adds its own entries to, by the key
// path the plan names them under in Kept: four of the platform patch and
// one of the dex-app configmap patch. Each keeps the entries on record the
// render does not carry, in that list and nowhere else.
const (
	ListTrustedAudiences = "muster.muster.oauth.server.trustedAudiences"
	ListExtraAudience    = "kagent.oauth2-proxy.extraArgs.oidc-extra-audience"
	ListEdgeAudiences    = "agent-platform-mcps.agentgateway.jwt.extraProviders[*].audiences"
	// ListControllerAudiences is the kagent controller's list of the clients
	// whose people's tokens it accepts, which the meta chart also gives the
	// controller route's JWT policy.
	ListControllerAudiences = "kagent.controller.auth.audiences"
	ListTrustedPeers        = listStaticClients + "." + keyAuthenticator + "." + keyTrustedPeers
	// ListAllowedCallers is the chat gateway's list of the platform workloads
	// allowed to call its team reviews: the policy names the platform's own,
	// an installation the other teams' that run there (the hub's sweeps).
	ListAllowedCallers = "klausGateway.reviews.allowedCallers"
	// ListTrustedIssuers is muster's list of the issuers it validates tokens
	// of, one entry per issuer: the render's where it carries one, every
	// issuer the record trusts besides kept whole.
	ListTrustedIssuers = "muster.muster.oauth.server.trustedIssuers"

	keyAuthenticator    = "dexK8SAuthenticator"
	keyTrustedPeers     = "trustedPeers"
	keyIssuer           = "issuer"
	keyAudiences        = "audiences"
	keyAllowedAudiences = "allowedAudiences"
)

// LiveLists are the audience lists of the platform patch whose merged value
// a live object carries whole: the values the HelmRelease reads, the kagent
// UI's flag, muster's config. The live probes hold them against the render
// with the entries the commit kept (Kept), not against the bare render.
var LiveLists = []string{ListTrustedAudiences, ListExtraAudience, ListControllerAudiences, ListAllowedCallers}

// LiveKept holds the audience identifiers and complete issuer digests used
// for live verification, in kept's order. Never nil for none.
func LiveKept(kept []Kept) []Kept {
	out := []Kept{}
	for _, k := range kept {
		if slices.Contains(LiveLists, k.List) || (k.List == ListTrustedIssuers && k.Digest != "") {
			out = append(out, k)
		}
	}
	return out
}

// LiveKept are the entries of p's audience lists its files keep beside the
// render (LiveKept), over all its files; nil when it keeps none.
func (p Installation) LiveKept() []Kept {
	var kept []Kept
	for _, f := range p.Files {
		kept = append(kept, LiveKept(f.Kept)...)
	}
	return kept
}

// joinedLists are the lists of the platform patch the plan merges as a
// comma-separated set (keepJoined), by key path: one scalar on the file,
// whose entries the comparison addresses as <path>[<entry>].
var joinedLists = []string{ListExtraAudience}

// JoinedList says whether the leaf at yamlPath of the file at path is one
// the plan merges as a comma-separated set: the scalar's entries are
// compared as a set, each addressed as yamlPath[entry].
func JoinedList(path, yamlPath string) bool {
	return strings.HasSuffix(path, platformPatchFile) && slices.Contains(joinedLists, yamlPath)
}

// keepAudiences answers rendered with every entry of current's audience
// lists that rendered does not carry — muster's trustedAudiences, the kagent
// controller's audiences, the kagent UI's comma-separated oidc-extra-audience (merged as a set, written back
// comma-joined), the audiences of the edge's JWT provider of the same issuer,
// the chat gateway's review callers — after the render's, in current's
// order, with every entry of muster's private hosts that
// platformPublicNamespace.privateHosts does not own (keepPrivateHosts), and
// with every key the definition keeps (the removals of kind kept:
// keptPlatformKeys), and every held key whose keptWhile path the render
// carries (heldPlatformKeys), as it is on record, and names what it kept. The render
// carries the ids the definition knows: its own clients and the portals'. An
// id the installation trusts besides is its own and stays in the list it is
// in, nowhere else: a peer of the authenticator is no audience of the kagent
// UI. A list the render lacks (the UI's without kagent, the edge's off the 4
// line, the reviews' without a gateway) keeps nothing: the component does not
// run. Nothing kept leaves rendered as it is.
func keepAudiences(rendered, current []byte) ([]byte, []Kept, error) {
	_, cur, err := mapping(current)
	if err != nil {
		return nil, nil, err
	}
	doc, ren, err := mapping(rendered)
	if err != nil {
		return nil, nil, err
	}
	exchangeIssuer := renderedBrokerIssuer(ren)
	var kept []Kept
	trusted := append(slices.Clone(musterServerPath), "trustedAudiences")
	keepList(at(ren, trusted...), at(cur, trusted...), ListTrustedAudiences, &kept)
	controller := strings.Split(ListControllerAudiences, ".")
	keepList(at(ren, controller...), at(cur, controller...), ListControllerAudiences, &kept)
	for _, list := range joinedLists {
		keys := strings.Split(list, ".")
		keepJoined(at(ren, keys...), at(cur, keys...), list, &kept)
	}
	providers := []string{mcpsValuesKey, "agentgateway", "jwt", "extraProviders"}
	keepProviders(at(ren, providers...), at(cur, providers...), &kept)
	callers := strings.Split(ListAllowedCallers, ".")
	keepList(at(ren, callers...), at(cur, callers...), ListAllowedCallers, &kept)
	issuers := strings.Split(ListTrustedIssuers, ".")
	keepIssuers(at(ren, issuers...), at(cur, issuers...), &kept)
	keepPrivateHosts(ren, cur, &kept)
	keepSubtrees(ren, cur, keptPaths(ren, keptPlatformKeys, heldPlatformKeys), &kept)
	keepWorkspaceManagerValues(ren, cur, &kept)
	if err := enforceBrokerIssuer(ren, exchangeIssuer); err != nil {
		return nil, nil, err
	}
	if len(kept) == 0 {
		return rendered, nil, nil
	}
	out, err := encode(doc)
	return out, kept, err
}

// keepList appends to the sequence ren every scalar of the sequence cur that
// ren does not carry, in cur's order, each recorded under list; a side that
// is no sequence keeps nothing.
func keepList(ren, cur *yaml.Node, list string, kept *[]Kept) {
	if ren == nil || ren.Kind != yaml.SequenceNode || cur == nil || cur.Kind != yaml.SequenceNode {
		return
	}
	for _, item := range cur.Content {
		if item.Kind != yaml.ScalarNode || item.Value == "" || contains(ren, item.Value) {
			continue
		}
		ren.Content = append(ren.Content, item)
		ren.Style = 0
		*kept = append(*kept, Kept{List: list, Entry: item.Value})
	}
}

// keepJoined merges into the scalar ren — oidc-extra-audience, the
// StringSlice flag the chart's extraArgs map takes as one comma-separated
// value — every id of cur that ren lacks: the same scalar, or a list in a
// hand-written patch. The set is written back comma-joined, ren's ids
// first, each kept id recorded under list.
func keepJoined(ren, cur *yaml.Node, list string, kept *[]Kept) {
	if ren == nil || ren.Kind != yaml.ScalarNode || cur == nil {
		return
	}
	ids := SplitJoined(ren.Value)
	for _, id := range audienceIDs(cur) {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
			*kept = append(*kept, Kept{List: list, Entry: id})
		}
	}
	ren.Value = strings.Join(ids, ",")
}

// keepProviders merges into each JWT provider of the sequence ren the
// audiences of cur's provider with the same issuer: the audiences are the
// issuer's, another issuer's are not this provider's.
func keepProviders(ren, cur *yaml.Node, kept *[]Kept) {
	if ren == nil || ren.Kind != yaml.SequenceNode || cur == nil || cur.Kind != yaml.SequenceNode {
		return
	}
	for _, r := range ren.Content {
		issuer := entry(r, keyIssuer)
		if issuer == nil {
			continue
		}
		for _, c := range cur.Content {
			if i := entry(c, keyIssuer); i != nil && i.Value == issuer.Value {
				keepList(entry(r, keyAudiences), entry(c, keyAudiences), ListEdgeAudiences, kept)
			}
		}
	}
}

// keepIssuers merges into the sequence ren of muster's trusted issuers the
// record's entries by issuer: an issuer on record keeps its entry whole in
// place of the render's — its audiences and private-address allowances are
// the installation's — and an issuer the render lacks is appended, each
// recorded under ListTrustedIssuers. A side that is no sequence keeps
// nothing; a list the render lacks is kept whole as one of the definition's
// kept keys.
func keepIssuers(ren, cur *yaml.Node, kept *[]Kept) {
	if ren == nil || ren.Kind != yaml.SequenceNode || cur == nil || cur.Kind != yaml.SequenceNode {
		return
	}
	for _, c := range cur.Content {
		issuer := entry(c, keyIssuer)
		if issuer == nil || issuer.Value == "" {
			continue
		}
		replaced := false
		for i, r := range ren.Content {
			if ri := entry(r, keyIssuer); ri != nil && ri.Value == issuer.Value {
				ren.Content[i], replaced = c, true
			}
		}
		if !replaced {
			ren.Content = append(ren.Content, c)
		}
		ren.Style = 0
		*kept = append(*kept, Kept{List: ListTrustedIssuers, Entry: issuer.Value})
	}
}

// audienceIDs are the ids a node of oidc-extra-audience carries: the
// comma-separated scalar split, or a list's scalars, each trimmed, none
// empty.
func audienceIDs(n *yaml.Node) []string {
	switch n.Kind {
	case yaml.ScalarNode:
		return SplitJoined(n.Value)
	case yaml.SequenceNode:
		var ids []string
		for _, item := range n.Content {
			if item.Kind == yaml.ScalarNode {
				ids = append(ids, SplitJoined(item.Value)...)
			}
		}
		return ids
	}
	return nil
}

// SplitJoined splits a comma-separated list of ids, trimmed, none empty: the
// entries of a scalar the plan merges as a set.
func SplitJoined(s string) []string {
	var ids []string
	for _, id := range strings.Split(s, ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// contains says whether the sequence seq carries the scalar value.
func contains(seq *yaml.Node, value string) bool {
	for _, item := range seq.Content {
		if item.Kind == yaml.ScalarNode && item.Value == value {
			return true
		}
	}
	return false
}

// at is the node under the key path keys in the mapping m; nil where a key
// is absent or the node on the way is no mapping.
func at(m *yaml.Node, keys ...string) *yaml.Node {
	for _, key := range keys {
		if m = entry(m, key); m == nil {
			return nil
		}
	}
	return m
}
