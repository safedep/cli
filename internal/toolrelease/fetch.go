package toolrelease

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/safedep/dry/log"
	"github.com/safedep/dry/release/verifier"
)

// The limits stop a server that sends too much from filling the memory.
const (
	maxDocumentBytes int64 = 4 << 20
	maxArchiveBytes  int64 = 512 << 20
)

// HTTPFetcher gets files over https. It follows no redirect, because a
// redirect could send a request to another host.
type HTTPFetcher struct {
	client *http.Client
}

var _ verifier.Fetcher = (*HTTPFetcher)(nil)

// NewHTTPFetcher returns a fetcher over client, or over a default client when client is nil.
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
	return f.fetch(ctx, raw, maxDocumentBytes)
}

func (f *HTTPFetcher) fetch(ctx context.Context, raw string, limit int64) ([]byte, error) {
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
	defer func() {
		if err := resp.Body.Close(); err != nil {
			log.Warnf("toolrelease: close the response of %s: %v", raw, err)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("toolrelease: fetch %s: HTTP %d", raw, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("toolrelease: fetch %s: %w", raw, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("toolrelease: fetch %s: %w", raw, errTooLarge)
	}
	return data, nil
}

var errTooLarge = errors.New("the response is larger than the limit")

// releaseFetcher fetches each document once, so the verifier checks the same
// release record that chose the artifact.
type releaseFetcher struct {
	f       *HTTPFetcher
	archive string
	docs    map[string][]byte
}

func (r *releaseFetcher) Fetch(ctx context.Context, raw string) ([]byte, error) {
	if raw == r.archive {
		return r.f.fetch(ctx, raw, maxArchiveBytes)
	}
	if data, ok := r.docs[raw]; ok {
		return data, nil
	}
	data, err := r.f.fetch(ctx, raw, maxDocumentBytes)
	if err != nil {
		return nil, err
	}
	r.docs[raw] = data
	return data, nil
}
