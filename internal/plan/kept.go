package plan

import (
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/definitions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
)

// keptPlatformKeys are the key paths of the agent-platform configmap patch
// (platformPatchFile) the definition keeps as they are on record: its
// removals of kind kept — keys whose replacement (a shared default, an object
// under extras) is not on the fleet yet, or that a person sets by hand for a
// while (muster's profiling address). The plan carries each from the file
// on record into the render where the render lacks it, so a reconcile never
// removes it and the comparison finds it as defined; the removal's reason
// says what has to land, or to end, before the key goes.
var keptPlatformKeys = mustKeptKeys(installations.AgentPlatform, definitions.KindConfigMap)

// heldPlatformKeys are the removals of the agent-platform configmap patch
// the plan keeps from the record only while the render carries their
// keptWhile path: a key that goes with a chart release the installation may
// not run yet.
var heldPlatformKeys = mustHeldKeys(installations.AgentPlatform, definitions.KindConfigMap)

// mustKeptKeys reads the definition's kept keys under the prefix; the
// definitions are embedded, so a removals.yaml that does not read fails the
// build's tests, never a call.
func mustKeptKeys(capability, prefix string) []string {
	keys, err := definitions.KeptKeys(capability, prefix)
	if err != nil {
		panic(err)
	}
	return keys
}

// mustHeldKeys reads the definition's held keys under the prefix, as
// mustKeptKeys does.
func mustHeldKeys(capability, prefix string) []definitions.HeldKey {
	keys, err := definitions.HeldKeys(capability, prefix)
	if err != nil {
		panic(err)
	}
	return keys
}

// keptPaths are the kept keys and the held keys whose keptWhile path the
// render ren carries, read before anything is carried into it.
func keptPaths(ren *yaml.Node, kept []string, held []definitions.HeldKey) []string {
	paths := slices.Clone(kept)
	for _, h := range held {
		if at(ren, strings.Split(h.While, ".")...) != nil {
			paths = append(paths, h.Path)
		}
	}
	return paths
}

// keepSubtrees carries into the mapping ren every key path of paths that the
// mapping cur holds and ren lacks — the node as it is on record, comments
// included, under mappings created on the way with the record's keys and
// their comments — and records each under the path above it (List) by its
// last key (Entry). A key carried in, kept or
// created on the way, takes its place in the record's order (insert), so a
// record the render equals reads back byte for byte whatever order the
// definition lists its kept keys in. A path ren carries is the definition's:
// nothing is copied. A path that meets a scalar or a list on the way in ren
// has no place there and is left out.
func keepSubtrees(ren, cur *yaml.Node, paths []string, kept *[]Kept) {
	for _, p := range paths {
		keys := strings.Split(p, ".")
		c := at(cur, keys...)
		if c == nil || at(ren, keys...) != nil {
			continue
		}
		parent := mappingAt(ren, cur, keys[:len(keys)-1])
		if parent == nil {
			continue
		}
		// The record's key node goes with its value: a comment above the key
		// hangs on the key, not on the value.
		onRecord := at(cur, keys[:len(keys)-1]...)
		insert(parent, onRecord, keyOf(onRecord, keys[len(keys)-1]), c)
		*kept = append(*kept, Kept{List: strings.Join(keys[:len(keys)-1], "."), Entry: keys[len(keys)-1]})
	}
}

// ownValueParents are blocks the definition renders part of, inside or
// beside a kept block of the installation's own: where the render carries
// one as a mapping, each key the record holds under it and the render lacks
// is carried in, so a rendered input never drops the installation's own
// keys beside it.
var ownValueParents = []string{
	"workspaces",
	"workspace-manager", "workspace-manager.oauth",
	"components.toolchain-manager",
	"toolchain-manager", "toolchain-manager.github", "toolchain-manager.github.oauth",
}

func keepOwnValues(ren, cur *yaml.Node, kept *[]Kept) {
	var paths []string
	for _, path := range ownValueParents {
		keys := strings.Split(path, ".")
		if r := at(ren, keys...); r == nil || r.Kind != yaml.MappingNode {
			continue
		}
		parent := at(cur, keys...)
		if parent == nil || parent.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(parent.Content); i += 2 {
			paths = append(paths, path+"."+parent.Content[i].Value)
		}
	}
	keepSubtrees(ren, cur, paths, kept)
}

// mappingAt is the mapping under the key path keys in ren, each mapping on
// the way that ren lacks created where the record's mapping cur has its key
// (insert), with the record's key node and its comments; nil where a key on
// the way holds a scalar or a list in ren.
func mappingAt(ren, cur *yaml.Node, keys []string) *yaml.Node {
	parent := ren
	for i, k := range keys {
		next := entry(parent, k)
		if next == nil {
			next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			onRecord := at(cur, keys[:i]...)
			insert(parent, onRecord, keyOf(onRecord, k), next)
		} else if next.Kind != yaml.MappingNode {
			return nil
		}
		parent = next
	}
	return parent
}

// insert puts the entry key: value into the mapping m where the record's
// mapping cur has it: before the first key of m that follows it on record,
// at the end where none does. A key only the render carries takes no part.
func insert(m, cur *yaml.Node, key, value *yaml.Node) {
	m.Style = 0
	after := false
	pos := len(m.Content)
	for i := 0; cur != nil && i+1 < len(cur.Content); i += 2 {
		k := cur.Content[i].Value
		if k == key.Value {
			after = true
			continue
		}
		if !after {
			continue
		}
		for j := 0; j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == k && j < pos {
				pos = j
			}
		}
	}
	m.Content = slices.Insert(m.Content, pos, key, value)
}

// keyNode is a mapping key.
func keyNode(key string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tagStr, Value: key}
}

// keyOf is the key node of key in the mapping m, comments and all; a fresh
// key node where m lacks it.
func keyOf(m *yaml.Node, key string) *yaml.Node {
	if m != nil {
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				return m.Content[i]
			}
		}
	}
	return keyNode(key)
}
