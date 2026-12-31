package plan

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/definitions"
)

// The keys and paths the tests name.
const kagentKey, musterKey, musterConfigPath, postgresKey = kagentName, "muster", "muster.muster", "postgres"

// The kagent paths the kept and held keys hang under.
const providersPath, modelConfigsPath, controllerPath = "kagent.providers", "kagent.modelConfigs", "kagent.controller"

// The definition's platform patch as it renders without the keys the fleet
// still carries by hand: no trusted issuers, no connector pin, no resources,
// no model pick, the policy's review callers only.
const renderedPlatformPatchLean = `# Rendered by giantswarm-platform-manager, agent-platform definition. Do not edit by hand.
kagent:
  providers:
    anthropic:
      apiKeySecretRef: kagent-anthropic-key
muster:
  muster:
    oauth:
      server:
        existingSecret: muster-oauth
        trustedAudiences:
          - dex-k8s-authenticator
klausGateway:
  reviews:
    enabled: true
    allowedCallers:
      - system:serviceaccount:agent-platform:giantswarm-repo-manager
`

// The installation's patch on record: every kept key of the definition with a
// value of its own, one of them commented, a review caller of another team's
// sweep, and the keep switch of a move the fleet has completed, which no entry
// keeps any more.
const currentPlatformPatchKept = `kagent:
  providers:
    anthropic:
      # the installation's own pick, until the fleet default is right for it
      model: claude-opus-5
    annotations:
      ui.giantswarm.io/display-name: Anthropic Opus 5
  modelConfigs:
    - name: anthropic-opus-5
      provider: Anthropic
  controller:
    nodeSelector:
      karpenter.sh/capacity-type: on-demand
    volumes:
      - name: cnpg-dsn
        secret:
          secretName: kagent-pg-kagent-v3-app
  harnesses:
    - name: claude
      runtime: claude
postgres:
  databases:
    # the controller refuses the kagent_v2 schema
    kagent-v3:
      name: kagent_v3
  affinity:
    podAntiAffinityType: preferred
    nodeSelector:
      karpenter.sh/capacity-type: on-demand
agentgateway:
  topologySpreadConstraints:
    - maxSkew: 1
      topologyKey: kubernetes.io/hostname
      whenUnsatisfiable: ScheduleAnyway
muster:
  resources:
    limits:
      memory: 1Gi
  muster:
    # muster 6 keeps its workflow runs here
    postgres:
      existingSecret: muster-history-app
      secretKey: uri
    workflowRuns:
      retention: 720h
    oauth:
      server:
        dex:
          connectorId: giantswarm-ad
        providerTokenRefreshThreshold: 25m
        trustedIssuers:
          - issuer: https://irsa.example.io
            allowedAudiences:
              - kagent
klausGateway:
  reviews:
    allowedCallers:
      - system:serviceaccount:agent-platform:giantswarm-repo-manager
      - system:serviceaccount:marge:marge-shield-sweep
agent-platform-mcps:
  defaults:
    keep: true
`

func TestKeepAudiencesCarriesTheKeptKeysFromTheRecord(t *testing.T) {
	out, kept, err := keepAudiences([]byte(renderedPlatformPatchLean), []byte(currentPlatformPatchKept))
	if err != nil {
		t.Fatal(err)
	}
	_, ren, err := mapping(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"muster.muster.oauth.server.trustedIssuers",
		"muster.muster.oauth.server.dex.connectorId",
		"muster.muster.oauth.server.providerTokenRefreshThreshold",
		"muster.muster.postgres.existingSecret",
		"muster.muster.postgres.secretKey",
		"muster.muster.workflowRuns.retention",
		"muster.resources.limits.memory",
		"kagent.providers.anthropic.model",
		"kagent.providers.annotations",
		modelConfigsPath,
		"kagent.controller.nodeSelector",
		"kagent.controller.volumes",
		"kagent.harnesses",
		"postgres.affinity.nodeSelector",
		"postgres.databases.kagent-v3.name",
		"agentgateway.topologySpreadConstraints",
	} {
		if at(ren, strings.Split(path, ".")...) == nil {
			t.Errorf("%s: not carried into the render:\n%s", path, out)
		}
	}
	if n := at(ren, "agent-platform-mcps"); n != nil {
		t.Errorf("agent-platform-mcps.defaults.keep: a key no entry keeps stays out of the render (drift), got %v", n)
	}
	if n := at(ren, "muster", "muster", "oauth", "server", "dex", "connectorId"); n == nil || n.Value != "giantswarm-ad" {
		t.Errorf("connectorId: the record's pin stands, got %v", n)
	}
	if n := at(ren, kagentName, "providers", "anthropic", "apiKeySecretRef"); n == nil || n.Value != "kagent-anthropic-key" {
		t.Errorf("the render's own leaf under a kept path's parent is untouched, got %v", n)
	}
	for _, comment := range []string{"# the installation's own pick", "# the controller refuses the kagent_v2 schema", "# muster 6 keeps its workflow runs here"} {
		if !strings.Contains(string(out), comment) {
			t.Errorf("the record's comment goes with the kept key %q:\n%s", comment, out)
		}
	}
	callers := at(ren, "klausGateway", "reviews", "allowedCallers")
	if callers == nil || len(callers.Content) != 2 || callers.Content[1].Value != "system:serviceaccount:marge:marge-shield-sweep" {
		t.Errorf("allowedCallers: the other team's sweep is kept after the policy's, got %v", callers)
	}
	want := []Kept{
		{List: ListAllowedCallers, Entry: "system:serviceaccount:marge:marge-shield-sweep"},
		{List: "kagent.providers.anthropic", Entry: "model"},
		{List: providersPath, Entry: "annotations"},
		{List: kagentKey, Entry: "modelConfigs"},
		{List: musterKey, Entry: "resources"},
		{List: "muster.muster.oauth.server.dex", Entry: "connectorId"},
		{List: "muster.muster.oauth.server", Entry: "trustedIssuers"},
		{List: "muster.muster.oauth.server", Entry: "providerTokenRefreshThreshold"},
		{List: musterConfigPath, Entry: postgresKey},
		{List: musterConfigPath, Entry: "workflowRuns"},
		{List: controllerPath, Entry: "nodeSelector"},
		{List: postgresKey, Entry: "affinity"},
		{List: postgresKey, Entry: "databases"},
		{List: controllerPath, Entry: "volumes"},
		{List: kagentKey, Entry: "harnesses"},
		{List: "agentgateway", Entry: "topologySpreadConstraints"},
	}
	for _, w := range want {
		if !slices.Contains(kept, w) {
			t.Errorf("kept lacks %+v; kept: %+v", w, kept)
		}
	}
	if slices.Contains(kept, Kept{List: "agent-platform-mcps", Entry: "defaults"}) {
		t.Errorf("agent-platform-mcps.defaults is nobody's kept key; kept: %+v", kept)
	}
}

// A render without kagent.providers, the meta chart that declares no model:
// the held keys under it and kagent.modelConfigs stay on record only, so the
// reconcile removes them, while the unconditionally kept keys are carried.
func TestKeepAudiencesDropsHeldKeysWithoutTheirPath(t *testing.T) {
	rendered := strings.Replace(renderedPlatformPatchLean, "kagent:\n  providers:\n    anthropic:\n      apiKeySecretRef: kagent-anthropic-key\n", "kagent:\n  oauth2-proxy:\n    config:\n      existingSecret: kagent-oauth2-proxy-credentials\n", 1)
	if rendered == renderedPlatformPatchLean {
		t.Fatal("the lean render no longer carries kagent.providers as the test expects")
	}
	out, kept, err := keepAudiences([]byte(rendered), []byte(currentPlatformPatchKept))
	if err != nil {
		t.Fatal(err)
	}
	_, ren, err := mapping(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{providersPath, modelConfigsPath} {
		if at(ren, strings.Split(path, ".")...) != nil {
			t.Errorf("%s: carried into a render without kagent.providers:\n%s", path, out)
		}
	}
	if at(ren, kagentName, "controller", "nodeSelector") == nil || !slices.Contains(kept, Kept{List: controllerPath, Entry: "nodeSelector"}) {
		t.Errorf("an unconditionally kept key is still carried; kept: %+v", kept)
	}
}

// A record whose kept keys stand in another order than the definition lists
// them (the controller's volumes before its resources, Postgres' databases
// before the render's own key, a kept key ahead of the render's first): the
// render with the record's kept keys carried in is the record, byte for byte,
// and the plan reads it unchanged.
func TestKeepAudiencesCarriesKeptKeysInTheRecordsOrder(t *testing.T) {
	rendered, err := os.ReadFile(filepath.Join("testdata", "kept-order", "rendered.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	record, err := os.ReadFile(filepath.Join("testdata", "kept-order", "record.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	out, kept, err := keepAudiences(rendered, record)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) == 0 {
		t.Fatal("the record's kept keys are carried in, got none")
	}
	if string(out) != string(record) {
		t.Errorf("the render with the kept keys carried in is the record byte for byte:\n--- got\n%s\n--- want\n%s", out, record)
	}
	if c, _, _ := change(string(record), nil, string(out)); c != ChangeUnchanged {
		t.Errorf("a record the render equals reads %s, want %s", c, ChangeUnchanged)
	}
}

func TestKeepAudiencesLeavesTheRenderWithNothingOnRecord(t *testing.T) {
	out, kept, err := keepAudiences([]byte(renderedPlatformPatchLean), []byte("kagent:\n  providers:\n    anthropic:\n      apiKeySecretRef: other\n"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != renderedPlatformPatchLean || len(kept) != 0 {
		t.Errorf("nothing to keep: the render stands byte for byte, got kept %+v:\n%s", kept, out)
	}
}

func TestKeepSubtreesLeavesTheRendersOwnKeyAndAPathThroughAScalar(t *testing.T) {
	_, ren, err := mapping([]byte("kagent:\n  providers:\n    anthropic:\n      apiKeySecretRef: kagent-anthropic-key\nmuster:\n  resources: none\n"))
	if err != nil {
		t.Fatal(err)
	}
	_, cur, err := mapping([]byte("kagent:\n  providers:\n    anthropic:\n      apiKeySecretRef: other\nmuster:\n  resources:\n    limits:\n      memory: 1Gi\n"))
	if err != nil {
		t.Fatal(err)
	}
	var kept []Kept
	keepSubtrees(ren, cur, []string{"kagent.providers.anthropic.apiKeySecretRef", "muster.resources.limits"}, &kept)
	if n := at(ren, kagentName, "providers", "anthropic", "apiKeySecretRef"); n.Value != "kagent-anthropic-key" {
		t.Errorf("a key the render carries is the definition's, got %q", n.Value)
	}
	if n := at(ren, "muster", "resources"); n.Kind != yaml.ScalarNode || len(kept) != 0 {
		t.Errorf("a path through a scalar has no place: nothing copied, got %v kept %+v", n, kept)
	}
}

func TestKeepWorkspaceManagerValues(t *testing.T) {
	current := []byte(`workspace-manager:
  providers:
    - name: github
  muster:
    mcpServer:
      auth:
        requiredAudiences: [dex-k8s-authenticator]
  oauth:
    trustedAudiences: [legacy-client]
    encryptionKey:
      secretKeyRef:
        name: workspace-manager-oauth
`)
	rendered := []byte(`workspace-manager:
  githubOAuth:
    provider: github
  oauth:
    encryptionKey:
      secretKeyRef:
        name: workspace-manager-oauth
`)
	out, _, err := keepAudiences(rendered, current)
	if err != nil {
		t.Fatal(err)
	}
	_, values, err := mapping(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"providers", "muster.mcpServer.auth.requiredAudiences", "oauth.trustedAudiences", "oauth.encryptionKey.secretKeyRef.name"} {
		if at(values, append([]string{"workspace-manager"}, strings.Split(path, ".")...)...) == nil {
			t.Errorf("workspace-manager.%s is missing from the merged values", path)
		}
	}
}

func TestKeepToolchainManagerValuesBesideItsGitHubClient(t *testing.T) {
	current := []byte(`components:
  toolchain-manager:
    enabled: true
toolchain-manager:
  sourceOwners: [giantswarm]
  github:
    appInstallURL: https://github.com/apps/agents/installations/new
    oauth:
      client:
        id: former-client
`)
	rendered := []byte(`components:
  toolchain-manager:
    valuesFromRefs:
      - kind: Secret
        name: toolchain-manager-valkey
toolchain-manager:
  github:
    oauth:
      client:
        id: github-toolchain-client
`)
	out, _, err := keepAudiences(rendered, current)
	if err != nil {
		t.Fatal(err)
	}
	_, values, err := mapping(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"components.toolchain-manager.enabled", "components.toolchain-manager.valuesFromRefs", "toolchain-manager.sourceOwners", "toolchain-manager.github.appInstallURL"} {
		if at(values, strings.Split(path, ".")...) == nil {
			t.Errorf("%s is missing from the merged values", path)
		}
	}
	if n := at(values, "toolchain-manager", "github", "oauth", "client", "id"); n == nil || n.Value != "github-toolchain-client" {
		t.Errorf("the rendered client is the definition's, got %v", n)
	}
}

func TestKeptPlatformKeysReadTheDefinition(t *testing.T) {
	for _, want := range []string{"muster.muster.oauth.server.trustedIssuers", "muster.muster.oauth.server.dex.connectorId", "muster.muster.oauth.server.providerTokenRefreshThreshold", "muster.muster.postgres", "muster.muster.workflowRuns", "kagent.controller.nodeSelector", "postgres.affinity", "postgres.databases", "kagent.controller.volumes", "kagent.harnesses", "components.toolchain-manager", "toolchain-manager", "kagent.controller.sessionToolImageEgressOrigins", "agent-manager.agentChart", "components.default-agent.versionRange", "agentManager.migration", "agentgateway.topologySpreadConstraints", "kagent.substrateWorkerPool.template.tolerations", "kagent.config.runtimeDefaults"} {
		if !slices.Contains(keptPlatformKeys, want) {
			t.Errorf("the agent-platform definition keeps %s; kept keys: %v", want, keptPlatformKeys)
		}
	}
	for _, want := range []string{providersPath + ".anthropic.model", providersPath + ".annotations", modelConfigsPath} {
		if !slices.Contains(heldPlatformKeys, definitions.HeldKey{Path: want, While: providersPath}) {
			t.Errorf("the agent-platform definition holds %s while the render carries kagent.providers; held keys: %v", want, heldPlatformKeys)
		}
		if slices.Contains(keptPlatformKeys, want) {
			t.Errorf("%s is held, never kept unconditionally; kept keys: %v", want, keptPlatformKeys)
		}
	}
	if slices.Contains(keptPlatformKeys, "agent-platform-mcps.defaults") {
		t.Errorf("agent-platform-mcps.defaults left with the M19 entry; kept keys: %v", keptPlatformKeys)
	}
	for _, k := range keptPlatformKeys {
		if strings.Contains(k, ":") || strings.Contains(k, "[") || strings.Contains(k, "<") {
			t.Errorf("a kept key is a plain path of mapping keys, got %q", k)
		}
	}
}

func TestWorkerResourceBudgetSurvivesReconciliation(t *testing.T) {
	const workerPoolKey = "substrateWorkerPool"
	current := []byte(`kagent:
  substrateWorkerPool:
    image: installation-image
    template:
      resources:
        requests:
          cpu: 100m
          memory: 256Mi
        limits:
          cpu: "2"
          memory: 3Gi
      nodeSelector:
        pool: installation-pool
`)
	output, kept, err := keepAudiences([]byte(renderedPlatformPatchLean), current)
	require.NoError(t, err)
	_, rendered, err := mapping(output)
	require.NoError(t, err)
	_, recorded, err := mapping(current)
	require.NoError(t, err)
	path := []string{kagentKey, workerPoolKey, "template", ListResources}
	var recordedResources, renderedResources map[string]any
	require.NoError(t, at(recorded, path...).Decode(&recordedResources))
	require.NotNil(t, at(rendered, path...))
	require.NoError(t, at(rendered, path...).Decode(&renderedResources))
	require.Equal(t, recordedResources, renderedResources)
	require.Contains(t, kept, Kept{List: "kagent.substrateWorkerPool.template", Entry: ListResources})
	require.Nil(t, at(rendered, kagentKey, workerPoolKey, "image"))
	require.Nil(t, at(rendered, kagentKey, workerPoolKey, "template", "nodeSelector"))

	repeated, _, err := keepAudiences([]byte(renderedPlatformPatchLean), output)
	require.NoError(t, err)
	require.Equal(t, output, repeated)
}

// The actors' memory default goes with the worker budget kept above it: a
// reconcile carries it from the record, and a second reconcile over its own
// output changes nothing.
func TestActorMemoryDefaultSurvivesReconciliation(t *testing.T) {
	current := []byte(`kagent:
  config:
    runtimeDefaults:
      memory: 3Gi
`)
	output, kept, err := keepAudiences([]byte(renderedPlatformPatchLean), current)
	require.NoError(t, err)
	_, rendered, err := mapping(output)
	require.NoError(t, err)
	memory := at(rendered, kagentKey, "config", "runtimeDefaults", "memory")
	require.NotNil(t, memory)
	require.Equal(t, "3Gi", memory.Value)
	require.Contains(t, kept, Kept{List: "kagent.config", Entry: "runtimeDefaults"})

	repeated, _, err := keepAudiences([]byte(renderedPlatformPatchLean), output)
	require.NoError(t, err)
	require.Equal(t, output, repeated)
}

// The Substrate workers' tolerations are the installation's (the taint of a
// NodePool of its own): a reconcile carries them from the record, and a
// second reconcile over its own output changes nothing.
func TestWorkerTolerationsSurviveReconciliation(t *testing.T) {
	current := []byte(`kagent:
  substrateWorkerPool:
    template:
      tolerations:
        - key: giantswarm.io/on-demand
          operator: Exists
`)
	output, kept, err := keepAudiences([]byte(renderedPlatformPatchLean), current)
	require.NoError(t, err)
	_, rendered, err := mapping(output)
	require.NoError(t, err)
	tolerations := at(rendered, kagentKey, "substrateWorkerPool", "template", "tolerations")
	require.NotNil(t, tolerations)
	var got []map[string]string
	require.NoError(t, tolerations.Decode(&got))
	require.Equal(t, []map[string]string{{"key": "giantswarm.io/on-demand", "operator": "Exists"}}, got)
	require.Contains(t, kept, Kept{List: "kagent.substrateWorkerPool.template", Entry: "tolerations"})

	repeated, _, err := keepAudiences([]byte(renderedPlatformPatchLean), output)
	require.NoError(t, err)
	require.Equal(t, output, repeated)
}

// An installation moving its agents to agent chart 3.x by hand (the line, the
// default agent's range with it, the migration's preflight, cutover and image):
// a reconcile carries all three from the record into the render, next to the
// render's own agent-manager and component keys, and a second reconcile over
// its own output changes nothing.
func TestAgentChartLineAndMigrationSurviveReconciliation(t *testing.T) {
	rendered := []byte(renderedPlatformPatchLean + `agent-manager:
  oauth:
    enabled: true
agentManager:
  route:
    hostname: agent-manager.example.io
components:
  default-agent:
    enabled: false
`)
	current := []byte(`agent-manager:
  agentChart:
    # the 3.x line, giantswarm/giantswarm#38902
    semver: ">=3.0.0 <4.0.0"
  oauth:
    enabled: false
agentManager:
  route:
    hostname: other.example.io
  migration:
    preflightSemver: ">=3.0.0 <4.0.0"
    cutover: true
    image:
      tag: 4.1.0-rc.2
components:
  default-agent:
    enabled: true
    versionRange: ">=3.0.0 <4.0.0"
`)
	const v3 = ">=3.0.0 <4.0.0"
	output, kept, err := keepAudiences(rendered, current)
	require.NoError(t, err)
	_, ren, err := mapping(output)
	require.NoError(t, err)
	for path, want := range map[string]string{
		"agent-manager.agentChart.semver":        v3,
		"components.default-agent.versionRange":  v3,
		"agentManager.migration.preflightSemver": v3,
		"agentManager.migration.cutover":         "true",
		"agentManager.migration.image.tag":       "4.1.0-rc.2",
	} {
		n := at(ren, strings.Split(path, ".")...)
		require.NotNil(t, n, "%s: not carried into the render:\n%s", path, output)
		require.Equal(t, want, n.Value, path)
	}
	for path, want := range map[string]string{
		"agent-manager.oauth.enabled":      "true",
		"agentManager.route.hostname":      "agent-manager.example.io",
		"components.default-agent.enabled": "false",
	} {
		n := at(ren, strings.Split(path, ".")...)
		require.NotNil(t, n, path)
		require.Equal(t, want, n.Value, "%s: the render's own key is the definition's", path)
	}
	require.Contains(t, string(output), "# the 3.x line, giantswarm/giantswarm#38902")
	for _, w := range []Kept{
		{List: testAgentManagerApp, Entry: "agentChart"},
		{List: "components.default-agent", Entry: "versionRange"},
		{List: "agentManager", Entry: "migration"},
	} {
		require.Contains(t, kept, w)
	}

	repeated, _, err := keepAudiences(rendered, output)
	require.NoError(t, err)
	require.Equal(t, string(output), string(repeated))
}

// muster's profiling address set by hand for an investigation, under muster's
// own values after the render's OAuth section and before the connector
// admins: a reconcile carries the block from the record, its comment and
// quotes included, so the render is the record byte for byte. Once the person
// removes the block by hand, the render stands and nothing is kept.
func TestMusterObservabilitySurvivesReconciliation(t *testing.T) {
	const rendered = `muster:
  muster:
    oauth:
      server:
        existingSecret: muster-oauth
  # Giant Swarm's connector admins.
  rbac:
    mcpServerEditor:
      subjects: []
`
	record := strings.Replace(rendered, "  # Giant Swarm's", `    # Go runtime profiles for an investigation, read with kubectl port-forward.
    observability:
      profiling:
        bindAddress: "127.0.0.1:6060"
  # Giant Swarm's`, 1)
	require.NotEqual(t, rendered, record)
	for _, tc := range []struct {
		name, record, want string
		wantKept           []Kept
	}{
		{"the block on record", record, record, []Kept{{List: musterConfigPath, Entry: "observability"}}},
		{"the block removed by hand", rendered, rendered, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, kept, err := keepAudiences([]byte(rendered), []byte(tc.record))
			require.NoError(t, err)
			require.Equal(t, tc.want, string(out))
			require.ElementsMatch(t, tc.wantKept, kept)
		})
	}
}

// The agentgateway controller's spread set by hand, the chart's node spread
// restated with a zone constraint beside it, on a render without agentgateway:
// a reconcile carries the list from the record under an agentgateway mapping
// created on the way, its comments included, so the render is the record byte
// for byte and the plan reads it unchanged.
func TestAgentgatewaySpreadSurvivesReconciliation(t *testing.T) {
	const rendered = `kagent:
  providers:
    anthropic:
      apiKeySecretRef: kagent-anthropic-key
muster:
  muster:
    oauth:
      server:
        existingSecret: muster-oauth
`
	record := strings.Replace(rendered, "muster:\n", `# Zone spread; every node here carries topology.kubernetes.io/zone.
agentgateway:
  topologySpreadConstraints:
    # the chart's default node spread
    - maxSkew: 1
      topologyKey: kubernetes.io/hostname
      whenUnsatisfiable: ScheduleAnyway
      labelSelector:
        matchLabels:
          app.kubernetes.io/name: agentgateway
    - maxSkew: 1
      topologyKey: topology.kubernetes.io/zone
      whenUnsatisfiable: ScheduleAnyway
      labelSelector:
        matchLabels:
          app.kubernetes.io/name: agentgateway
muster:
`, 1)
	require.NotEqual(t, rendered, record)
	out, kept, err := keepAudiences([]byte(rendered), []byte(record))
	require.NoError(t, err)
	require.Equal(t, record, string(out))
	require.Equal(t, []Kept{{List: "agentgateway", Entry: "topologySpreadConstraints"}}, kept)
	c, _, _ := change(record, nil, string(out))
	require.Equal(t, ChangeUnchanged, c)

	repeated, _, err := keepAudiences([]byte(rendered), out)
	require.NoError(t, err)
	require.Equal(t, string(out), string(repeated))
}
