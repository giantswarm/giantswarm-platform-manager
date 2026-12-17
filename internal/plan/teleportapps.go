package plan

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const managedTeleportApps = "platform.giantswarm.io/managed-teleport-apps"

func isClusterAppManifest(path string) bool {
	return strings.HasPrefix(path, "management-clusters/") && strings.HasSuffix(path, "/"+render.ClusterAppManifest)
}

func keepTeleportApps(rendered, current []byte) ([]byte, []Kept, error) {
	out, err := reconcileTeleportApps(rendered, current)
	return out, nil, err
}

func disableTeleportApps(r Removal, file render.File, remaining []remainingFile) Removal {
	target := file.Content
	if len(remaining) > 0 {
		target = remaining[0].file.Content
	} else {
		var apps render.TeleportApps
		if err := yaml.Unmarshal(target, &apps); err != nil {
			return r.failed(err)
		}
		apps.Kinds = slices.DeleteFunc(apps.Kinds, func(kind string) bool {
			return kind != render.DexTunnelApp && kind != render.KubernetesTunnelApp
		})
		target = apps.File().Content
	}
	content, err := reconcileTeleportApps(target, []byte(r.Current))
	if err != nil {
		return r.failed(err)
	}
	if string(content) == r.Current {
		r.Change = ChangeUnchanged
	} else {
		r.Change, r.Content = ChangeUpdate, string(content)
	}
	return r
}

func reconcileTeleportApps(rendered, current []byte) ([]byte, error) {
	var desired render.TeleportApps
	if err := yaml.Unmarshal(rendered, &desired); err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(current))
	var documents []*yaml.Node
	var configMap, values, agent *yaml.Node
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		documents = append(documents, &doc)
		if len(doc.Content) != 1 || teleportValue(doc.Content[0], "kind") != "ConfigMap" {
			continue
		}
		root := doc.Content[0]
		raw := entry(entry(root, "data"), "values")
		if raw == nil || raw.Kind != yaml.ScalarNode {
			continue
		}
		parsed, mapping, err := mapping([]byte(raw.Value))
		if err != nil {
			return nil, err
		}
		global := entry(mapping, "global")
		teleport := entry(entry(entry(global, "apps"), "teleportKubeAgent"), "values")
		if teleport == nil || teleportValue(global, "managementCluster") != desired.Installation {
			continue
		}
		if configMap != nil {
			return nil, fmt.Errorf("multiple Teleport values ConfigMaps for %s", desired.Installation)
		}
		configMap, values, agent = root, parsed, teleport
	}
	if configMap == nil {
		return nil, fmt.Errorf("no Teleport values ConfigMap for %s", desired.Installation)
	}
	if agent.Kind != yaml.MappingNode {
		return nil, errors.New("teleportKubeAgent.values must be a mapping")
	}
	metadata, err := nodeUnder(configMap, "metadata", yaml.MappingNode)
	if err != nil {
		return nil, err
	}
	annotations, err := nodeUnder(metadata, "annotations", yaml.MappingNode)
	if err != nil {
		return nil, err
	}
	previous := map[string]bool{}
	for name := range strings.SplitSeq(teleportValue(annotations, managedTeleportApps), ",") {
		if name == "" {
			continue
		}
		kind, ok := strings.CutSuffix(name, "-"+desired.Installation)
		if !ok || teleportAppURI(kind) == "" {
			return nil, fmt.Errorf("invalid managed Teleport application %q", name)
		}
		previous[name] = true
	}
	lists, err := teleportAppLists(agent)
	if err != nil {
		return nil, err
	}
	changed := false
	for _, list := range lists {
		updated, err := mergeTeleportApps(list, desired, previous)
		if err != nil {
			return nil, err
		}
		changed = changed || updated
	}
	if changed {
		reencoded, err := encode(values)
		if err != nil {
			return nil, err
		}
		entry(entry(configMap, "data"), "values").Value = string(reencoded)
	}
	names := make([]string, 0, len(desired.Kinds))
	for _, kind := range desired.Kinds {
		names = append(names, kind+"-"+desired.Installation)
	}
	slices.Sort(names)
	managed := strings.Join(names, ",")
	if !changed && teleportValue(annotations, managedTeleportApps) == managed {
		return current, nil
	}
	setYAMLString(annotations, managedTeleportApps, managed)
	var out bytes.Buffer
	if bytes.HasPrefix(current, []byte("---\n")) {
		out.WriteString("---\n")
	}
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	for _, doc := range documents {
		if err := enc.Encode(doc); err != nil {
			return nil, err
		}
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func teleportAppLists(agent *yaml.Node) ([]*yaml.Node, error) {
	nested := entry(agent, "teleport-kube-agent")
	if nested != nil && nested.Kind != yaml.MappingNode {
		return nil, errors.New("teleport-kube-agent must be a mapping")
	}
	var lists []*yaml.Node
	for _, apps := range []*yaml.Node{entry(agent, "apps"), entry(nested, "apps")} {
		if apps == nil {
			continue
		}
		if apps.Kind == yaml.AliasNode {
			apps = apps.Alias
		}
		if apps == nil || apps.Kind != yaml.SequenceNode {
			return nil, errors.New("the Teleport apps must be a list")
		}
		if !slices.Contains(lists, apps) {
			lists = append(lists, apps)
		}
	}
	if len(lists) == 0 {
		return nil, errors.New("no existing Teleport apps list")
	}
	return lists, nil
}

func mergeTeleportApps(list *yaml.Node, desired render.TeleportApps, previous map[string]bool) (bool, error) {
	changed := false
	wanted := map[string]string{}
	for _, kind := range desired.Kinds {
		if teleportAppURI(kind) == "" {
			return false, fmt.Errorf("unknown federation Teleport app %q", kind)
		}
		wanted[kind+"-"+desired.Installation] = kind
	}
	seen := map[string]bool{}
	var items []*yaml.Node
	for _, item := range list.Content {
		name := teleportValue(item, keyName)
		if name == "" || seen[name] {
			return false, fmt.Errorf("invalid or duplicate Teleport app name %q", name)
		}
		seen[name] = true
		kind, keep := wanted[name]
		if !keep && previous[name] {
			changed = true
			continue
		}
		if keep {
			labels := entry(item, "labels")
			if teleportValue(labels, "app") != kind || teleportValue(labels, "cluster") != desired.Installation || teleportValue(labels, "customer") != render.TeleportCustomer {
				return false, fmt.Errorf("the Teleport app %s has unexpected access labels", name)
			}
			uri, address := teleportAppURI(kind), name+".teleport.giantswarm.io"
			if teleportValue(item, "uri") != uri || teleportValue(item, "public_addr") != address {
				if !previous[name] {
					return false, fmt.Errorf("the Teleport app %s has a different URI or public address", name)
				}
				setYAMLString(item, "uri", uri)
				setYAMLString(item, "public_addr", address)
				changed = true
			}
		}
		items = append(items, item)
	}
	for _, kind := range desired.Kinds {
		name := kind + "-" + desired.Installation
		if seen[name] {
			continue
		}
		fields := render.Map{
			{Key: keyName, Value: name},
			{Key: "uri", Value: teleportAppURI(kind)},
			{Key: "public_addr", Value: name + ".teleport.giantswarm.io"},
			{Key: "labels", Value: map[string]string{"app": kind, "cluster": desired.Installation, "customer": render.TeleportCustomer}},
		}
		if kind == render.KubernetesTunnelApp {
			fields = append(fields, render.Entry{Key: "tls", Value: render.Map{
				{Key: "mode", Value: "verify-server-name"},
				{Key: "allowed_cas_files", Value: []string{"/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"}},
			}})
		}
		_, app, err := mapping(render.MustYAML(fields))
		if err != nil {
			return false, err
		}
		items = append(items, app)
		changed = true
	}
	list.Content = items
	return changed, nil
}

func teleportAppURI(kind string) string {
	switch kind {
	case render.DexTunnelApp:
		return "http://dex.giantswarm.svc.cluster.local:5556"
	case render.AgentgatewayTunnelApp:
		return "tcp://agentgateway.agent-platform.svc.cluster.local:8080"
	case render.KubernetesTunnelApp:
		return "https://kubernetes.default.svc:443"
	case "mcp-kubernetes", "mcp-prometheus", "mcp-capi":
		return "http://" + kind + "." + kind + ".svc.cluster.local:8080"
	}
	return ""
}

func teleportValue(mapping *yaml.Node, key string) string {
	if node := entry(mapping, key); node != nil {
		return node.Value
	}
	return ""
}

func setYAMLString(mapping *yaml.Node, key, value string) {
	if node := entry(mapping, key); node != nil {
		node.SetString(value)
		return
	}
	mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: tagStr, Value: key}, &yaml.Node{Kind: yaml.ScalarNode, Tag: tagStr, Value: value})
	mapping.Style = 0
}
