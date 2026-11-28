package dexsplit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// extraSecret is the first extra client's inline secret.
const extraSecret = pathExtraClients + ".0." + keySecret

// call is one command a fake Runner saw.
type call struct {
	dir, stdin string
	argv       []string
}

func recorder(answer func(argv []string) ([]byte, error)) (Runner, *[]call) {
	var calls []call
	return func(_ context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, error) {
		argv := append([]string{name}, args...)
		calls = append(calls, call{dir: dir, stdin: string(stdin), argv: argv})
		return answer(argv)
	}, &calls
}

// exitError is a real *exec.ExitError with code 1 and stderr.
func exitError(t *testing.T, stderr string) error {
	t.Helper()
	err := exec.Command("false").Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Skip("no false(1)")
	}
	ee.Stderr = []byte(stderr)
	return ee
}

func TestSOPSVaultCopySecret(t *testing.T) {
	repo := t.TempDir()
	_ = os.WriteFile(filepath.Join(repo, ".sops.yaml"), []byte("creation_rules: []\n"), 0o600)
	run, calls := recorder(func(argv []string) ([]byte, error) {
		if argv[1] == "decrypt" {
			return []byte("oidc:\n  extraStaticClients:\n    - id: kagent\n      secret: the-value\n"), nil
		}
		return nil, nil
	})
	v, _ := NewVault(VaultSOPS, run)
	src := Ref{File: filepath.Join(repo, "installations/x/apps/dex-app/secret-values.yaml.patch"), Path: extraSecret}
	dst := filepath.Join(repo, "management-clusters/x/extras/dex/dex-client-kagent-secret.yaml")
	if err := v.CopySecret(context.Background(), src, dst, "dex-client-kagent", "giantswarm", "secret"); err != nil {
		t.Fatal(err)
	}
	c := (*calls)[1]
	want := "sops encrypt --input-type yaml --output-type yaml --filename-override management-clusters/x/extras/dex/dex-client-kagent-secret.yaml --output management-clusters/x/extras/dex/dex-client-kagent-secret.yaml"
	if strings.Join(c.argv, " ") != want || c.dir != repo {
		t.Errorf("encrypt %q in %s, want %q in %s", strings.Join(c.argv, " "), c.dir, want, repo)
	}
	for _, s := range []string{"name: dex-client-kagent", "namespace: giantswarm", "secret: the-value", "kind: Secret"} {
		if !strings.Contains(c.stdin, s) {
			t.Errorf("the manifest lacks %q:\n%s", s, c.stdin)
		}
	}
	if strings.Contains(strings.Join(c.argv, " "), "the-value") {
		t.Error("the value is an argument")
	}
}

func TestSOPSVaultUnsetAndReveal(t *testing.T) {
	run, calls := recorder(func(argv []string) ([]byte, error) {
		return []byte("oidc:\n  extraStaticClients:\n    - id: kagent\n      secret: the-value\n"), nil
	})
	v, _ := NewVault(VaultSOPS, run)
	if err := v.Unset(context.Background(), "/r/p.yaml.patch", []string{pathExtraClients, "oidc.staticClients.muster"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join((*calls)[1].argv, " "); got != `sops unset --input-type yaml --output-type yaml p.yaml.patch ["oidc"]["staticClients"]["muster"]` {
		t.Errorf("unset %s", got)
	}
	got, err := v.Reveal(context.Background(), "/r/p.yaml.patch", []string{"oidc.extraStaticClients.0.id"})
	if err != nil || got["oidc.extraStaticClients.0.id"] != kagent || len(got) != 1 {
		t.Errorf("reveal %v, %v", got, err)
	}
}

func TestSOPSVaultErrorNamesNoValue(t *testing.T) {
	run, _ := recorder(func([]string) ([]byte, error) {
		return nil, exitError(t, "some noise\nError: no identity matched any of the recipients")
	})
	v, _ := NewVault(VaultSOPS, run)
	_, err := v.Reveal(context.Background(), "/r/p.yaml", []string{"a"})
	if err == nil || !strings.HasSuffix(err.Error(), "Error: no identity matched any of the recipients") {
		t.Fatalf("err %v", err)
	}
}

func TestSOPSVaultRekey(t *testing.T) {
	decrypted := "oidc:\n  customer:\n    connectors:\n      - id: corporate\n        connectorType: oidc\n        connectorConfig: |\n          clientSecret: the-value\n      - id: hub-exchange\n        connectorType: oidc\n        insecure: true\n"
	run, calls := recorder(func(argv []string) ([]byte, error) {
		if argv[1] == "decrypt" {
			return []byte(decrypted), nil
		}
		return nil, nil
	})
	v, _ := NewVault(VaultSOPS, run)
	if err := v.Rekey(context.Background(), "/r/p.yaml.patch", "oidc.customer.connectors"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls %v, want decrypt and set", *calls)
	}
	c := (*calls)[1]
	want := `sops set --input-type yaml --output-type yaml --value-stdin p.yaml.patch ["oidc"]["customer"]["connectors"]`
	if strings.Join(c.argv, " ") != want || c.dir != "/r" {
		t.Errorf("set %q in %s, want %q in /r", strings.Join(c.argv, " "), c.dir, want)
	}
	if strings.Contains(strings.Join(c.argv, " "), "the-value") {
		t.Error("the value is an argument")
	}
	wantValue := `{"corporate":{"connectorConfig":"clientSecret: the-value\n","connectorType":"oidc"},"hub-exchange":{"connectorType":"oidc","insecure":true}}`
	if c.stdin != wantValue {
		t.Errorf("stdin %s, want %s", c.stdin, wantValue)
	}
}

func TestSOPSVaultRekeyLeavesAMap(t *testing.T) {
	run, calls := recorder(func([]string) ([]byte, error) {
		return []byte("oidc:\n  customer:\n    connectors:\n      corporate:\n        connectorType: oidc\n"), nil
	})
	v, _ := NewVault(VaultSOPS, run)
	if err := v.Rekey(context.Background(), "/r/p.yaml.patch", "oidc.customer.connectors"); err != nil || len(*calls) != 1 {
		t.Fatalf("err %v, calls %v: want the map left as it is", err, *calls)
	}
}
