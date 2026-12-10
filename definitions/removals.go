package definitions

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Removal is one key of an installation's fileset that no input of the
// capability's schema renders: the renderer drops it for the reason given.
// Key paths use the file prefixes and the normalisation of schema.json's
// x-renders; Kind names the removal's class as the capability's removals.yaml
// documents it.
type Removal struct {
	Key    string `yaml:"key"`
	Kind   string `yaml:"kind"`
	Reason string `yaml:"reason"`
	// KeptWhile, on a removal of another kind, is a key path of the same
	// file: while the render carries it, the plan keeps the key from the
	// record as it keeps one of kind kept; once the render lacks it, the key
	// goes for the reason given.
	KeptWhile string `yaml:"keptWhile,omitempty"`
}

// RemovalKept is the kind of a removal the plan does not remove: a key of a
// file the definition writes whole whose replacement is not on the fleet yet
// — a shared default not landed, an object under extras not created — or
// that a person sets by hand for a while (muster's profiling address during
// an investigation). The plan carries the key from the record into the
// render, the pull request never removes it, the comparison finds it as
// defined, and the reason says what has to land, or to end, before the key
// goes.
const RemovalKept = "kept"

// RemovalHub is the kind of a removal that is a section of the hub's Dev
// Portal, which the definition does not render: the comparison plans its
// removal like any other's, and a commit whose plan removes one the record
// carries with a value is held for the installation, naming the sections —
// the definition would turn the hub's portal into a customer's.
const RemovalHub = "hub"

// RemovalTemplate is the kind of a removal the shared template renders: the
// installation's patch repeats a value the shared defaults set on every
// installation, so its removal changes nothing that runs.
const RemovalTemplate = "template"

// RemovalMigration is the kind of a removal that is a value the fleet
// carries today and no input of the definition renders: it moves to where it
// belongs or goes. It never names a leaf the render carries.
const RemovalMigration = "migration"

// RemovalOtherDefinition is the kind of a removal that is a key the
// capability hands to the other definition, which renders it in a file of
// its own: the customer-portal definition's agent-platform section, which
// the agent-platform definition's Component carries.
const RemovalOtherDefinition = "other-definition"

// RemovalDeletedFile is the kind of a removal that is a whole file under the
// installation's extras/ the definition no longer renders: a reconcile
// deletes it, takes the entry that lists it out of the kustomization.yaml of
// its directory, and lists the objects it declares for a person to delete —
// the fleet's Kustomization over extras/ does not prune. Its key is
// extras:<path under extras/>, a file and no YAML path, without
// placeholders. Without such a removal a reconcile keeps every file on
// record.
const RemovalDeletedFile = "deleted-file"

// DeletedFile is a removal of kind deleted-file: the file's path under the
// installation's extras/ and why it goes.
type DeletedFile struct {
	Path, Reason string
}

// DeletedFiles are the removals of kind deleted-file among rs, in file
// order.
func DeletedFiles(rs []Removal) []DeletedFile {
	var out []DeletedFile
	for _, r := range rs {
		if r.Kind == RemovalDeletedFile {
			out = append(out, DeletedFile{Path: strings.TrimPrefix(r.Key, KindExtras+":"), Reason: r.Reason})
		}
	}
	return out
}

// deletedFileKey says why a removal of kind deleted-file's key names no
// single file under extras/, or "".
func deletedFileKey(key string) string {
	p, ok := strings.CutPrefix(key, KindExtras+":")
	switch {
	case !ok:
		return "its key is extras:<path under extras/>"
	case strings.ContainsAny(p, " <>"):
		return "its key names one file: no YAML path, no placeholder"
	case p == "" || strings.HasPrefix(p, "/") || slices.Contains(strings.Split(p, "/"), ".."),
		!strings.HasSuffix(p, ".yaml") && !strings.HasSuffix(p, ".yml"):
		return "its key names a YAML file under extras/"
	case path.Base(p) == "kustomization.yaml":
		return "a kustomization is no file it deletes"
	}
	return ""
}

// KeptKeys are the key paths of a capability's removals of kind kept under
// the file prefix (KindConfigMap, …), the prefix cut off, in file order.
func KeptKeys(capability, prefix string) ([]string, error) {
	return keysOfKind(capability, prefix, RemovalKept)
}

// HeldKey is a removal's key path under a file prefix, the prefix cut off,
// that the plan keeps from the record while the render carries While.
type HeldKey struct {
	Path, While string
}

// HeldKeys are a capability's removals under the file prefix that carry
// keptWhile, in file order.
func HeldKeys(capability, prefix string) ([]HeldKey, error) {
	rs, err := Removals(capability)
	if err != nil {
		return nil, err
	}
	var out []HeldKey
	for _, r := range rs {
		if path, ok := strings.CutPrefix(r.Key, prefix+":"); ok && r.KeptWhile != "" {
			out = append(out, HeldKey{Path: path, While: r.KeptWhile})
		}
	}
	return out, nil
}

// TemplateKeys are the key paths of a capability's removals of kind template
// under the file prefix, the prefix cut off, in file order: the keys the
// shared defaults set alike.
func TemplateKeys(capability, prefix string) ([]string, error) {
	return keysOfKind(capability, prefix, RemovalTemplate)
}

// HandedKeys are the key paths of a capability's removals of kind
// other-definition under the file prefix (backstage:app-config, …), the
// prefix cut off, in file order: the keys the capability hands to the other
// definition.
func HandedKeys(capability, prefix string) ([]string, error) {
	return keysOfKind(capability, prefix, RemovalOtherDefinition)
}

// HubKeys are the key paths of a capability's removals of kind hub under the
// file prefix (backstage:app-config, …), the prefix cut off, in file order:
// the sections of the hub's Dev Portal.
func HubKeys(capability, prefix string) ([]string, error) {
	return keysOfKind(capability, prefix, RemovalHub)
}

// keysOfKind are the key paths of a capability's removals of kind under the
// file prefix, the prefix cut off, in file order.
func keysOfKind(capability, prefix, kind string) ([]string, error) {
	rs, err := Removals(capability)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rs {
		if path, ok := strings.CutPrefix(r.Key, prefix+":"); ok && r.Kind == kind {
			out = append(out, path)
		}
	}
	return out, nil
}

// Removals reads a capability's removals in file order. A removal without a
// key, a kind or a reason is an error naming the entry.
func Removals(capability string) ([]Removal, error) {
	raw, err := FS.ReadFile(capability + "/removals.yaml")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Removals []Removal `yaml:"removals"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s/removals.yaml: %w", capability, err)
	}
	for i, r := range doc.Removals {
		if r.Key == "" || r.Kind == "" || r.Reason == "" {
			return nil, fmt.Errorf("%s/removals.yaml: removal %d (%q): key, kind and reason are required", capability, i, r.Key)
		}
		if why := deletedFileKey(r.Key); r.Kind == RemovalDeletedFile && why != "" {
			return nil, fmt.Errorf("%s/removals.yaml: removal %d (%q) of kind %s: %s", capability, i, r.Key, RemovalDeletedFile, why)
		}
	}
	return doc.Removals, nil
}

// Migration is one key the definition renders that an installation enabled
// before the migration lacks: its absence from the record is the migration's
// planned addition, not drift. Key paths use the file prefixes and the
// normalisation of removals.yaml; the reason names the migration.
type Migration struct {
	Key    string `yaml:"key"`
	Reason string `yaml:"reason"`
}

// Migrations reads a capability's migrations in file order — the order the
// comparison tries them, a more specific key before one that covers it. A
// migration without a key or a reason is an error naming the entry.
func Migrations(capability string) ([]Migration, error) {
	raw, err := FS.ReadFile(capability + "/migrations.yaml")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Migrations []Migration `yaml:"migrations"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s/migrations.yaml: %w", capability, err)
	}
	for i, m := range doc.Migrations {
		if m.Key == "" || m.Reason == "" {
			return nil, fmt.Errorf("%s/migrations.yaml: migration %d (%q): key and reason are required", capability, i, m.Key)
		}
	}
	return doc.Migrations, nil
}

// Capabilities lists the capabilities the definitions carry: one directory each.
func Capabilities() ([]string, error) {
	entries, err := fs.ReadDir(FS, ".")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}
