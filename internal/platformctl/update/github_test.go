package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/giantswarm/go-selfupdate"
)

// listReleases asks a GitHub API answered by handler for the releases, as a
// person whose token is token.
func listReleases(t *testing.T, token string, handler http.HandlerFunc) error {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	source := &gitHubSource{token: func(context.Context) string { return token }, baseURL: server.URL + "/"}
	_, err := source.ListReleases(t.Context(), selfupdate.ParseSlug(Repository))
	return err
}

func TestReleasesAreReadWithThePersonsToken(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	for token, want := range map[string]string{"person": "Bearer person", "": ""} {
		var authorization string
		if err := listReleases(t, token, func(w http.ResponseWriter, r *http.Request) {
			authorization = r.Header.Get("Authorization")
			http.NotFound(w, r)
		}); err != nil {
			t.Fatal(err)
		}
		if authorization != want {
			t.Errorf("token %q: Authorization %q, want %q", token, authorization, want)
		}
	}
}

func TestARateLimitIsNamed(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	const howToAuthenticate = "set GITHUB_TOKEN or GH_TOKEN, or sign in with `gh auth login`"
	primary := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "60")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", "1790200800")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	}
	secondary := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"slow down","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api#about-secondary-rate-limits"}`))
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		token   string
		want    string
		advice  bool
	}{
		"anonymous":            {primary, "", "GitHub's rate limit refused the request until 22:00 UTC", true},
		"with a token":         {primary, "person", "GitHub's rate limit refused the request until 22:00 UTC", false},
		"anonymous, secondary": {secondary, "", "GitHub's rate limit refused the request", true},
	} {
		t.Run(name, func(t *testing.T) {
			err := listReleases(t, tc.token, tc.handler)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if got := strings.Contains(err.Error(), howToAuthenticate); got != tc.advice {
				t.Errorf("how to authenticate named: %t, want %t: %v", got, tc.advice, err)
			}
		})
	}
}

func TestAnotherRefusalIsNoRateLimit(t *testing.T) {
	err := listReleases(t, "person", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Resource not accessible"}`, http.StatusForbidden)
	})
	if err == nil || strings.Contains(err.Error(), "rate limit") {
		t.Errorf("error %v", err)
	}
}
