package endpoint

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeStats struct {
	in  StatsInput
	out *StatsResult
	err error
}

func (f *fakeStats) Stats(_ context.Context, in StatsInput) (*StatsResult, error) {
	f.in = in
	return f.out, f.err
}

func TestRunStatus_showsTheWindowTheServerCounted(t *testing.T) {
	asked := TimeWindow{Start: time.Unix(0, 0), End: time.Unix(0, 0).Add(120 * 24 * time.Hour)}
	served := TimeWindow{Start: time.Unix(0, 0).Add(30 * 24 * time.Hour), End: asked.End}

	cases := []struct {
		name       string
		served     TimeWindow
		wantWindow TimeWindow
		wantLabel  string
	}{
		{"server shortened the window", served, served, "last 2160h0m0s"},
		{"server returned no window", TimeWindow{}, asked, "last 2880h0m0s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeStats{out: &StatsResult{TotalEndpoints: 10, Window: tc.served}}
			res, err := runStatus(context.Background(), f, statusInput{Window: asked})
			require.NoError(t, err)
			assert.Equal(t, asked, f.in.Window)
			assert.Equal(t, tc.wantWindow, res.data.Window)
			assert.Contains(t, res.RenderPlain(), "window\t"+tc.wantLabel)
		})
	}
}
