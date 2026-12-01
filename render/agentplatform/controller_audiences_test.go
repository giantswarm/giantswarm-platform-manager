package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// TestKagentControllerAudiences holds the kagent controller's trusted
// audiences, which the meta chart also gives the controller route's JWT
// policy, to the clients whose people's tokens reach the kagent API: muster's
// client, the authenticator (the portals' exchanged tokens on every other
// installation) and the installation's own portals' clients. The kagent UI's
// client is not among them. An installation that runs no kagent writes none.
func TestKagentControllerAudiences(t *testing.T) {
	for _, shape := range shapes {
		t.Run(shape, func(t *testing.T) {
			input, secrets := loadInput(t, shape)
			in, err := Parse(input)
			require.NoError(t, err)
			result, err := Render(input, secrets, render.ModeCommit)
			require.NoError(t, err)
			patch := configmapPatch(t, result, in.Installation.Name)

			kagent, _ := patch["kagent"].(map[string]any)
			if !in.kagent() {
				require.Nil(t, kagent)
				return
			}
			want := []any{in.Installation.MusterClientID, componentMuster, authenticatorClient}
			for _, id := range in.portalAudiences() {
				want = append(want, id)
			}
			controller, _ := kagent["controller"].(map[string]any)
			auth, _ := controller["auth"].(map[string]any)
			require.Equal(t, want, auth["audiences"])
			require.NotContains(t, auth["audiences"], componentKagent)
		})
	}
}

func TestMusterClientIDs(t *testing.T) {
	uuid := &Input{Installation: Installation{MusterClientID: "00000000-0000-4000-8000-00000000000a"}}
	require.Equal(t, []string{"00000000-0000-4000-8000-00000000000a", componentMuster}, uuid.musterClientIDs())

	readable := &Input{Installation: Installation{MusterClientID: componentMuster}}
	require.Equal(t, []string{componentMuster}, readable.musterClientIDs())
}
