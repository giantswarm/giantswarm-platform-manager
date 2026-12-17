package installations

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

func TestReadStandaloneTunnelport(t *testing.T) {
	const release = `kind: HelmRelease
metadata: {name: tunnelport, namespace: flux-giantswarm}
spec:
  releaseName: tunnelport
  targetNamespace: agent-platform
  values:
    installNamespace: agent-platform
    trustBundle: {enabled: true, secretName: tunnelport-spiffe-bundle, tokenName: tunnelport-trust-bundle-token-gopher}
`
	const enabled = "resources: [./tunnelport/]\n"
	inst := Installation{Name: "gopher", Repositories: Repositories{ManagementClusters: "giantswarm/management-clusters"}}
	unreadable := errors.New("unreadable repository")
	tests := []struct {
		name        string
		release     string
		extras      string
		readErr     error
		want        bool
		errContains string
	}{
		{name: "included release", release: release, extras: enabled, want: true},
		{name: "unlisted release", release: release, extras: "resources: [./agent-platform/]\n"},
		{name: "release in Dex namespace", release: strings.ReplaceAll(release, "agent-platform", "giantswarm"), extras: enabled},
		{name: "no release", readErr: gh.ErrNotFound},
		{name: "unreadable release", readErr: unreadable, errContains: "unreadable repository"},
		{name: "wrong bundle", release: strings.ReplaceAll(release, "tunnelport-spiffe-bundle", "other-bundle"), extras: enabled, errContains: "platform trust bundle"},
		{name: "no bundle token", release: strings.ReplaceAll(release, ", tokenName: tunnelport-trust-bundle-token-gopher", ""), extras: enabled, errContains: "platform trust bundle"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			read := func(_ context.Context, repository, path string) (string, error) {
				require.Equal(t, inst.Repositories.ManagementClusters, repository)
				if path == TunnelportReleasePath(inst.Name) {
					return tt.release, tt.readErr
				}
				require.Equal(t, "management-clusters/gopher/extras/kustomization.yaml", path)
				return tt.extras, nil
			}
			got, err := readStandaloneTunnelport(t.Context(), inst, read)
			if tt.errContains != "" {
				require.ErrorContains(t, err, tt.errContains)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tt.want, got)
		})
	}
}

// fleetValues is teleport-fleet's tunnelport values in their shape: the
// fleet's hub reaching its targets' Dex (dex-osprey), and two targets
// reaching the hub's Dex through dex-heron, one of them also a second hub's.
const fleetValues = `tunnelport:
  consumers:
    heron: {installNamespace: agent-platform}
    osprey: {installNamespace: giantswarm}
    plover: {installNamespace: giantswarm}
  tunnels:
    - name: dex-osprey
      appLabels: {app: dex, cluster: osprey, customer: giantswarm}
      tokens:
        - {name: dex-osprey-bot-token, consumer: heron}
    - name: dex-heron
      appLabels: {app: dex, cluster: heron, customer: giantswarm}
      tokens:
        - {name: dex-heron-bot-token-osprey, consumer: osprey}
        - {name: dex-heron-bot-token-plover, consumer: plover}
    - name: kubernetes-heron
      appLabels: {app: kubernetes, cluster: heron, customer: giantswarm}
      tokens:
        - {name: kubernetes-heron-bot-token-osprey, consumer: osprey}
`

// A consumer reaches a hub's Dex through every tunnel whose app is a Dex on
// the hub's cluster with a token of the consumer's, its Service the tunnel's
// name in the consumer's install namespace: osprey reaches heron's Dex and
// not its own, heron reaches no hub's, a tunnel to another app or to a
// cluster that is not one of the consumer's hubs counts for nothing.
func TestFleetDexTunnels(t *testing.T) {
	const heron = "heron"
	f, err := parseFleetTunnels(fleetValues)
	require.NoError(t, err)

	got, err := f.dexTunnels("osprey", []string{heron, "kite"})
	require.NoError(t, err)
	require.Equal(t, map[string]render.HubTunnel{heron: {Service: "dex-heron", Namespace: "giantswarm"}}, got)

	got, err = f.dexTunnels("heron", []string{"gopher"})
	require.NoError(t, err)
	require.Empty(t, got)

	got, err = f.dexTunnels("osprey", []string{"kite"})
	require.NoError(t, err)
	require.Empty(t, got)

	delete(f.Tunnelport.Consumers, "plover")
	_, err = f.dexTunnels("plover", []string{heron})
	require.ErrorContains(t, err, "consumer plover has no installNamespace")

	f.Tunnelport.Tunnels = append(f.Tunnelport.Tunnels, f.Tunnelport.Tunnels[1])
	f.Tunnelport.Tunnels[3].Name = "dex-heron-again"
	_, err = f.dexTunnels("osprey", []string{heron})
	require.ErrorContains(t, err, "two tunnels to heron's Dex for osprey")

	_, err = parseFleetTunnels("tunnelport: [\n")
	require.Error(t, err)
}

// The trust bundle's Secret is the target's tunnelport release's: a release
// that writes no bundle, or installs outside Dex's namespace where Dex could
// not mount it, is an error.
func TestTunnelBundleSecret(t *testing.T) {
	const path = "management-clusters/osprey/extras/tunnelport/helm-release.yaml"
	release := func(ns, bundle string) string {
		return "apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata:\n  name: tunnelport\nspec:\n  values:\n    installNamespace: " + ns + "\n" + bundle
	}
	secret, err := bundleSecret(path, release("giantswarm", "    trustBundle:\n      enabled: true\n      secretName: osprey-spiffe-bundle\n      tokenName: tunnelport-trust-bundle-token-osprey\n"))
	require.NoError(t, err)
	require.Equal(t, "osprey-spiffe-bundle", secret)

	_, err = bundleSecret(path, release("giantswarm", "    trustBundle:\n      enabled: false\n      secretName: osprey-spiffe-bundle\n"))
	require.ErrorContains(t, err, "writes no trust bundle")

	_, err = bundleSecret(path, release("tunnelport", "    trustBundle:\n      enabled: true\n      secretName: osprey-spiffe-bundle\n"))
	require.ErrorContains(t, err, "not Dex's namespace giantswarm")

	_, err = bundleSecret(path, "spec: [\n")
	require.ErrorContains(t, err, path)
}
