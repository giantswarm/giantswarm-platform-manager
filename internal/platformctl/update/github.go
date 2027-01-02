package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/giantswarm/go-selfupdate"
	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/giantswarm-platform-manager/internal/platformctl/githubtoken"
)

// errRateLimited says GitHub refused a request for its rate limit.
var errRateLimited = errors.New("GitHub's rate limit refused the request")

// gitHubSource is GitHub's releases, read with the person's token when they
// have one and anonymously otherwise. The token is looked up at the first
// request: most commands ask GitHub nothing.
type gitHubSource struct {
	// token is the person's GitHub token, "" for none.
	token func(context.Context) string
	// baseURL is the GitHub API's; "" is api.github.com.
	baseURL string

	connect       sync.Once
	source        *selfupdate.GitHubSource
	connectErr    error
	authenticated bool
}

func (s *gitHubSource) connected(ctx context.Context) (*selfupdate.GitHubSource, error) {
	s.connect.Do(func() {
		token := s.token(ctx)
		s.authenticated = token != ""
		s.source, s.connectErr = selfupdate.NewGitHubSource(selfupdate.GitHubConfig{APIToken: token, EnterpriseBaseURL: s.baseURL})
	})
	return s.source, s.connectErr
}

// ListReleases implements selfupdate.Source.
func (s *gitHubSource) ListReleases(ctx context.Context, repository selfupdate.Repository) ([]selfupdate.SourceRelease, error) {
	source, err := s.connected(ctx)
	if err != nil {
		return nil, err
	}
	releases, err := source.ListReleases(ctx, repository)
	return releases, s.explain(err)
}

// DownloadReleaseAsset implements selfupdate.Source.
func (s *gitHubSource) DownloadReleaseAsset(ctx context.Context, release *selfupdate.Release, assetID int64) (io.ReadCloser, error) {
	source, err := s.connected(ctx)
	if err != nil {
		return nil, err
	}
	asset, err := source.DownloadReleaseAsset(ctx, release, assetID)
	return asset, s.explain(err)
}

// explain wraps a rate limit's refusal in errRateLimited, with how to
// authenticate for an anonymous request; any other error is returned as is.
func (s *gitHubSource) explain(err error) error {
	var until, advice string
	if rateLimit, ok := errors.AsType[*github.RateLimitError](err); ok {
		until = " until " + rateLimit.Rate.Reset.UTC().Format("15:04 UTC")
	} else if _, ok := errors.AsType[*github.AbuseRateLimitError](err); !ok {
		return err
	}
	if !s.authenticated {
		advice = "; requests without a token have a lower limit: " + githubtoken.HowToProvide
	}
	return fmt.Errorf("%w%s%s: %w", errRateLimited, until, advice, err)
}
