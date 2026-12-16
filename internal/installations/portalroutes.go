package installations

import (
	"context"
	"fmt"
)

// PortalRoutesToAgentPlatform checks the Backstage app-config on record in
// load order. Explicit endpoint overrides can keep a route active after
// federation policy has withdrawn the generated route.
func PortalRoutesToAgentPlatform(ctx context.Context, host Installation, target string, read Reader) (bool, error) {
	capability, _ := FindCapability(CustomerPortal)
	schema, err := capability.inputSchema()
	if err != nil {
		return false, err
	}
	files := newReadBackFiles(ctx, read, host, host.Name)
	config := map[string]any{}
	for _, file := range []string{portalAppConfigFile, portalFragmentFile} {
		spec, ok := schema.Files[file]
		if !ok {
			return false, fmt.Errorf("%s: schema: x-files does not declare %q", capability.Name, file)
		}
		doc, err := files.doc(file, spec)
		if err != nil {
			return false, err
		}
		mergeValues(config, doc)
	}
	return portalRoutesToAgentPlatform(config, target), nil
}

func portalRoutesToAgentPlatform(config map[string]any, target string) bool {
	installation, _ := lookup(config, []string{"gs", "installations", target})
	entry, _ := installation.(map[string]any)
	baseDomain, _ := entry["baseDomain"].(string)
	gatewayOrigin, _ := lookup(entry, splitKey("agentPlatform.agentgateway.origin"))
	musterEnabled, _ := lookup(entry, splitKey("agentPlatform.muster.enabled"))
	if baseDomain != "" && musterEnabled != false {
		return true
	}
	musterURL, _ := lookup(config, splitKey("muster.installations.[name="+target+"].url"))
	if url, ok := musterURL.(string); ok && url != "" {
		return true
	}

	// Backstage gives the explicit kagent map control over membership.
	overrides, _ := lookup(config, splitKey("agentPlatform.kagent.installations"))
	if explicit, ok := overrides.(map[string]any); ok {
		override, listed := explicit[target]
		if !listed || override == nil {
			return false
		}
		values, _ := override.(map[string]any)
		apiBaseURL, _ := values["apiBaseUrl"].(string)
		return apiBaseURL != "" || gatewayOrigin != nil || baseDomain != ""
	}
	kagentEnabled, _ := lookup(entry, splitKey("agentPlatform.kagent.enabled"))
	return kagentEnabled != false && (gatewayOrigin != nil || baseDomain != "")
}
