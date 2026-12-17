package duration

import (
	"testing"
	"time"

	dryduration "github.com/safedep/dry/duration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFormat(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want string
	}{
		{0, "0s"},
		{48 * time.Hour, "48h"},
		{168 * time.Hour, "168h"},
		{90 * time.Minute, "1h30m"},
		{30 * time.Second, "30s"},
		{time.Hour + 30*time.Second, "1h0m30s"},
		{1500 * time.Millisecond, "1.5s"},
	}
	for _, tt := range tests {
		got := Format(tt.in)
		assert.Equal(t, tt.want, got)
		back, err := dryduration.Parse(got)
		require.NoError(t, err)
		assert.Equal(t, tt.in, back, "Format must round trip through Parse")
	}
}

func TestValue(t *testing.T) {
	var d time.Duration
	v := NewValue(&d, 7*24*time.Hour)
	assert.Equal(t, "168h", v.String())
	require.NoError(t, v.Set("30d"))
	assert.Equal(t, 30*24*time.Hour, d)
	require.Error(t, v.Set("soon"))
	assert.Equal(t, "duration", v.Type())
}
