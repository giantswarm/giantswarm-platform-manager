package agentplatform

import (
	"errors"
	"strings"
	"testing"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The change-over is refused where the installation cannot take it, naming
// the input: on the 3 chart line, whose meta chart has no such value; under
// a hold of the meta chart on 4.190.0, which takes the key and does nothing
// with it; and with the organizations off, without which the meta chart
// refuses the render, naming the organizations' switch and both ways out. A
// hold on the release, with the organizations on, takes it.
func TestChangeOverRefusals(t *testing.T) {
	changeOver := map[string]any{"changeOver": true}
	for _, c := range []struct {
		name  string
		input func() (map[string]any, map[string]string)
		names string
	}{
		{caseLineThree, func() (map[string]any, map[string]string) {
			input, secrets := loadInput(t, shapePublicCustomer)
			input["platformPublicNamespace"] = changeOver
			return input, secrets
		}, "is the 4 chart line's"},
		{"a hold on the release that ignores the value", func() (map[string]any, map[string]string) {
			input, secrets := loadInput(t, shapeChangeOver)
			input["versions"] = map[string]any{keyChart: "~4.190.0"}
			return input, secrets
		}, "needs the meta chart " + changeOverChart + " or later"},
		{"the organizations off", func() (map[string]any, map[string]string) {
			input, secrets := loadInput(t, shapeChangeOver)
			delete(input, keyOrganizations)
			return input, secrets
		}, "turn the organizations on first (" + keyOrganizations + "." + keyEnabled + ": true), or turn the change-over off (" + inputChangeOver + ": false)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			input, secrets := c.input()
			_, err := Render(input, secrets, render.ModeCommit)
			if !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), inputChangeOver) || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("got %v, want ErrInput naming %s and %q", err, inputChangeOver, c.names)
			}
		})
	}
	t.Run("a hold on the release", func(t *testing.T) {
		input, secrets := loadInput(t, shapeChangeOver)
		input["versions"] = map[string]any{keyChart: "~4.191.0"}
		if _, err := Render(input, secrets, render.ModeCommit); err != nil {
			t.Fatal(err)
		}
	})
}
