package toolrelease

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A TUF server that sends the headers and then stops must not block
// `safedep tool install` and `safedep tool manifest sync` forever. The
// deadline of the caller ends the fetch of the trusted root, and the error
// says so.
func TestNewVerifierStopsAtTheDeadlineWhenTheTUFServerStalls(t *testing.T) {
	stop := make(chan struct{})
	reached := make(chan string, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- r.URL.Path
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })
	// The client sends each request for the Sigstore TUF mirror to the
	// stalled server.
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Scheme = "http"
		r.URL.Host = srv.Listener.Addr().String()
		r.Host = ""
		return http.DefaultTransport.RoundTrip(r)
	})}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()
	v, err := NewVerifier(ctx, t.TempDir(), client)

	assert.Nil(t, v)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(), "the Sigstore TUF server did not reply in time")
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.NotEmpty(t, reached, "the fetch reached the stalled server")
}

// A caller with no deadline, such as a command that runs without a
// timeout, still gets a fetch of the trusted root that ends.
func TestNewVerifierBoundsTheFetchOfACallerWithNoDeadline(t *testing.T) {
	errStop := errors.New("stop after the first request")
	var deadline time.Time
	var hasDeadline bool
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		deadline, hasDeadline = r.Context().Deadline()
		return nil, errStop
	})}

	start := time.Now()
	_, err := NewVerifier(context.Background(), t.TempDir(), client)

	require.ErrorIs(t, err, errStop)
	require.True(t, hasDeadline, "the TUF request carries a deadline")
	assert.WithinDuration(t, start.Add(trustedRootTimeout), deadline, 5*time.Second)
}
