package toolrelease

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pkg.safedep.io serves each file directly. A redirect could send the
// request to another host before any check, so the fetcher stops at it.
// A body above the limit could fill the memory before the digest check.
func TestFetchRefusesARedirectAnErrorAndAnOversizeBody(t *testing.T) {
	var reachedTarget bool
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reachedTarget = true
	}))
	t.Cleanup(target.Close)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, target.URL+"/file", http.StatusFound)
		case "/big":
			_, err := w.Write([]byte(strings.Repeat("x", 33)))
			assert.NoError(t, err)
		case "/document":
			_, err := w.Write([]byte(strings.Repeat("x", int(maxDocumentBytes)+1)))
			assert.NoError(t, err)
		case "/ok":
			_, err := w.Write([]byte("body"))
			assert.NoError(t, err)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	f := NewHTTPFetcher(srv.Client())

	tests := []struct {
		url  string
		want string
	}{
		{srv.URL + "/redirect", "HTTP 302"},
		{srv.URL + "/missing", "HTTP 404"},
		{srv.URL + "/big", "larger than the limit"},
		{strings.Replace(srv.URL, "https://", "http://", 1) + "/ok", "want an https URL"},
	}
	for _, tc := range tests {
		_, err := f.fetch(context.Background(), tc.url, 32)
		require.Error(t, err, tc.url)
		assert.Contains(t, err.Error(), tc.want)
	}
	assert.False(t, reachedTarget, "the fetcher must not follow the redirect")
	_, err := f.Fetch(context.Background(), srv.URL+"/document")
	require.Error(t, err, "Fetch reads the manifest and its bundle with the limit of a document")
	assert.Contains(t, err.Error(), "larger than the limit")

	body, err := f.fetch(context.Background(), srv.URL+"/ok", 32)
	require.NoError(t, err)
	assert.Equal(t, "body", string(body))
}
