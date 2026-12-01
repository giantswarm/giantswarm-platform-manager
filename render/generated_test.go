package render

import (
	"strings"
	"testing"
)

func TestEncodedDeclarationSharesTheNameNotThePlaceholder(t *testing.T) {
	raw := Generated{Name: "maple-backstage-dex-client-secret", Placeholder: Placeholder("maple-backstage-dex-client-secret"), Kind: Base64, Length: 32}
	encoded := raw.Encoded(EncodedBase64)
	if encoded.Name != raw.Name || encoded.Kind != raw.Kind || encoded.Length != raw.Length {
		t.Fatalf("the encoded declaration changed the value's name or shape: %+v", encoded)
	}
	if encoded.Encoding != EncodedBase64 || raw.Encoding != "" {
		t.Fatalf("encodings: raw %q, encoded %q", raw.Encoding, encoded.Encoding)
	}
	if want := "GENERATED(maple-backstage-dex-client-secret.base64)"; encoded.Placeholder != want {
		t.Fatalf("encoded placeholder %q, want %q", encoded.Placeholder, want)
	}
	if encoded.Placeholder == raw.Placeholder {
		t.Fatal("the raw and the encoded declaration share a placeholder")
	}
}

func TestIsMarker(t *testing.T) {
	for value, want := range map[string]bool{
		Placeholder("x"): true,
		Generated{Name: "x"}.Encoded(EncodedBase64).Placeholder: true,
		Supplied("plugins.github.clientId"):                     true,
		Missing("portal.organization"):                          true,
		"backstage":                                             false,
		"R0VORVJBVEVEKHgp":                                      false,
		"a GENERATED(x) inside a sentence":                      false,
		"":                                                      false,
	} {
		if got := IsMarker(value); got != want {
			t.Errorf("IsMarker(%q) = %v, want %v", value, got, want)
		}
	}
}

// TestEmbeddedKeyDeclaresTheValueItCarries writes the placeholder into the
// key's text and declares the value, so the commit step draws it and
// replaces the placeholder inside the text.
func TestEmbeddedKeyDeclaresTheValueItCarries(t *testing.T) {
	f := Secret("app", "ns", nil, EmbeddedKey("url", "redis://app:%s@valkey:6379", "maple-app-password", Alphanumeric, 32))
	want := "url: redis://app:GENERATED(maple-app-password)@valkey:6379\n" //nolint:gosec // a placeholder in a fixture, no credential
	if !strings.Contains(string(f.Content), want) {
		t.Fatalf("content lacks %q:\n%s", want, f.Content)
	}
	if len(f.Generated) != 1 || f.Generated[0].Name != "maple-app-password" || f.Generated[0].Placeholder != Placeholder("maple-app-password") || f.Generated[0].Kind != Alphanumeric || f.Generated[0].Length != 32 {
		t.Fatalf("declarations %+v", f.Generated)
	}
}
