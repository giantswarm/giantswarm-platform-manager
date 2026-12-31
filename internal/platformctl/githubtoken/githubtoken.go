// Package githubtoken finds the GitHub token the person already has on their
// machine.
package githubtoken

import (
	"context"
	"os/exec"
	"strings"
)

// Env are the variables Find reads, in order, before it asks the gh CLI.
var Env = []string{"GITHUB_TOKEN", "GH_TOKEN"}

// HowToProvide tells a person without a token where Find looks for one.
var HowToProvide = "set " + strings.Join(Env, " or ") + ", or sign in with `gh auth login`"

// Find is the person's GitHub token: the first of Env that is set, else `gh
// auth token`; "" when there is none. lookup is os.LookupEnv outside tests, gh
// the gh CLI's path ("" is gh on PATH).
func Find(ctx context.Context, lookup func(string) (string, bool), gh string) string {
	for _, name := range Env {
		if value, ok := lookup(name); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	if gh == "" {
		gh = "gh"
	}
	out, err := exec.CommandContext(ctx, gh, "auth", "token").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
