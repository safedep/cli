package toolrelease

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/safedep/dry/release/verifier"
)

// maxFetchBytes bounds one download. The largest archive of the suite is
// far below it, and a server that sends more cannot fill the memory.
var maxFetchBytes int64 = 512 << 20

// HTTPFetcher gets files over https. It follows no redirect: pkg.safedep.io
// serves each file directly, so a redirect means that something is wrong,
// and it could send a request to another host.
type HTTPFetcher struct {
	client *http.Client
}

var _ verifier.Fetcher = (*HTTPFetcher)(nil)

// NewHTTPFetcher returns a fetcher over client. A nil client gets a client
// with a timeout for one archive download.
func NewHTTPFetcher(client *http.Client) *HTTPFetcher {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &HTTPFetcher{client: &c}
}

// Fetch returns the body of an https URL that answers 200.
func (f *HTTPFetcher) Fetch(ctx context.Context, raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("toolrelease: fetch %q: %w", raw, err)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("toolrelease: fetch %s: want an https URL", raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, fmt.Errorf("toolrelease: fetch %s: %w", raw, err)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("toolrelease: fetch %s: %w", raw, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("toolrelease: fetch %s: HTTP %d", raw, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBytes+1))
	if err != nil {
		return nil, fmt.Errorf("toolrelease: fetch %s: %w", raw, err)
	}
	if int64(len(data)) > maxFetchBytes {
		return nil, fmt.Errorf("toolrelease: fetch %s: %w", raw, errTooLarge)
	}
	return data, nil
}

var errTooLarge = errors.New("the response is larger than the limit")
