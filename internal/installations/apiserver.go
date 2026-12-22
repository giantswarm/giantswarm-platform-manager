package installations

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/render/agentplatform"
)

// APIServer are the facts of the installation's API server on record: the
// cluster's values in cluster-app-manifests.yaml.
type APIServer struct {
	// ClaimMappings is how it maps an ID token of the installation's Dex to a
	// Kubernetes user; nil where the record does not say.
	ClaimMappings *agentplatform.ClaimMappings
	// ClaimMappingsError is why ClaimMappings is nil; empty where it is set.
	ClaimMappingsError string
	// AuditsSecretValues says an audit rule of the installation's own logs
	// Secrets with their content.
	AuditsSecretValues bool
}

// oidcValues is the cluster chart's global.controlPlane.oidc: one issuer of
// its own, and further ones with structured authentication on.
type oidcValues struct {
	oidcIssuer               `yaml:",inline"`
	StructuredAuthentication struct {
		Enabled bool         `yaml:"enabled"`
		Issuers []oidcIssuer `yaml:"issuers"`
	} `yaml:"structuredAuthentication"`
}

// oidcIssuer is one issuer of the cluster chart's values. ClaimMappings wins
// over the four flat keys, as the chart renders them.
type oidcIssuer struct {
	IssuerURL      string `yaml:"issuerUrl"`
	UsernameClaim  string `yaml:"usernameClaim"`
	UsernamePrefix string `yaml:"usernamePrefix"`
	GroupsClaim    string `yaml:"groupsClaim"`
	GroupsPrefix   string `yaml:"groupsPrefix"`
	ClaimMappings  struct {
		Username claimMapping `yaml:"username"`
		Groups   claimMapping `yaml:"groups"`
	} `yaml:"claimMappings"`
}

type claimMapping struct {
	Claim      string `yaml:"claim"`
	Prefix     string `yaml:"prefix"`
	Expression string `yaml:"expression"`
}

// auditRule is the part of an audit.k8s.io/v1 policy rule that says whether it
// logs a Secret's content.
type auditRule struct {
	Level     string `yaml:"level"`
	Resources []struct {
		Group     string   `yaml:"group"`
		Resources []string `yaml:"resources"`
	} `yaml:"resources"`
	NonResourceURLs []string `yaml:"nonResourceURLs"`
}

// readAPIServer reads the API server facts of inst from the cluster on record
// as the person. A record without a cluster or without any OIDC issuer is no
// error of the report, only the reason no mapping is known.
func readAPIServer(ctx context.Context, read Reader, inst Installation) (APIServer, error) {
	facts, err := apiServerOnRecord(ctx, read, inst)
	switch {
	case err != nil:
		facts.ClaimMappingsError = err.Error()
	case facts.ClaimMappings == nil:
		facts.ClaimMappingsError = fmt.Sprintf("%s in %s records no OIDC issuer", ClusterAppManifestPath(inst.Name), inst.Repositories.ManagementClusters)
	}
	return facts, err
}

func apiServerOnRecord(ctx context.Context, read Reader, inst Installation) (APIServer, error) {
	path := ClusterAppManifestPath(inst.Name)
	data, err := read(ctx, inst.Repositories.ManagementClusters, path)
	if errors.Is(err, gh.ErrNotFound) {
		return APIServer{}, nil
	}
	if err != nil {
		return APIServer{}, fmt.Errorf("the API server on record: %w", err)
	}
	app, err := parseClusterApp(data)
	if err != nil {
		return APIServer{}, fmt.Errorf("the API server on record: %s in %s: %w", path, inst.Repositories.ManagementClusters, err)
	}
	if app == nil {
		return APIServer{}, nil
	}
	rules := app.values.Cluster.Internal.AdvancedConfiguration.ControlPlane.APIServer.AuditPolicy.ExtraRules
	facts := APIServer{AuditsSecretValues: slices.ContainsFunc(rules, auditRule.logsSecretValues)}
	if facts.ClaimMappings, err = app.values.Global.ControlPlane.OIDC.mappingsOf("https://dex." + inst.BaseDomain); err != nil {
		return facts, fmt.Errorf("the API server on record: %s in %s: global.controlPlane.oidc: %w", path, inst.Repositories.ManagementClusters, err)
	}
	return facts, nil
}

// mappingsOf is how the API server maps the ID tokens of issuer; nil where the
// values name no issuer at all. Without
// structured authentication the chart sets the --oidc-* flags, where a username
// claim other than email with no prefix takes "<issuer>#", and the prefix "-"
// is none.
func (o oidcValues) mappingsOf(issuer string) (*agentplatform.ClaimMappings, error) {
	issuers := []oidcIssuer{o.oidcIssuer}
	if o.StructuredAuthentication.Enabled {
		issuers = append(issuers, o.StructuredAuthentication.Issuers...)
	}
	issuers = slices.DeleteFunc(issuers, func(i oidcIssuer) bool { return i.IssuerURL == "" })
	if len(issuers) == 0 {
		return nil, nil
	}
	i := slices.IndexFunc(issuers, func(i oidcIssuer) bool { return strings.TrimSuffix(i.IssuerURL, "/") == issuer })
	if i < 0 {
		return nil, fmt.Errorf("no issuer %s", issuer)
	}
	from := issuers[i]
	username, groups := from.ClaimMappings.Username, from.ClaimMappings.Groups
	if username.Expression != "" || groups.Expression != "" {
		return nil, fmt.Errorf("issuer %s maps a claim with an expression, which credential-api does not evaluate", issuer)
	}
	m := &agentplatform.ClaimMappings{
		Username: agentplatform.PrefixedClaim{Claim: firstOf(username.Claim, from.UsernameClaim, "sub"), Prefix: firstOf(username.Prefix, from.UsernamePrefix)},
		Groups:   agentplatform.PrefixedClaim{Claim: firstOf(groups.Claim, from.GroupsClaim), Prefix: firstOf(groups.Prefix, from.GroupsPrefix)},
	}
	if !o.StructuredAuthentication.Enabled {
		switch {
		case m.Username.Prefix == "-":
			m.Username.Prefix = ""
		case m.Username.Prefix == "" && m.Username.Claim != "email":
			m.Username.Prefix = from.IssuerURL + "#"
		}
	}
	return m, nil
}

// logsSecretValues says whether the rule logs the body of a request on
// Secrets, whoever sends it: a rule for some users or verbs still puts their
// Secrets in the log.
func (r auditRule) logsSecretValues() bool {
	if r.Level != "Request" && r.Level != "RequestResponse" {
		return false
	}
	if len(r.Resources) == 0 {
		return len(r.NonResourceURLs) == 0
	}
	for _, g := range r.Resources {
		if g.Group == "" && (len(g.Resources) == 0 || slices.Contains(g.Resources, "secrets") || slices.Contains(g.Resources, "*")) {
			return true
		}
	}
	return false
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
