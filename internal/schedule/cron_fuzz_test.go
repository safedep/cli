package schedule

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The crontab belongs to the person. An install or a remove of the job must
// keep each line outside the block of the job, and must refuse a crontab
// whose markers it cannot pair.
func FuzzCrontabKeepsTheLinesOutsideTheBlock(f *testing.F) {
	begin, end := cronMarkers("user-inventory")
	other, _ := cronMarkers("other")
	for _, seed := range []string{
		"",
		"\n\n",
		"MAILTO=dev\n0 1 * * * /usr/local/bin/backup\n",
		"a\n" + begin + "\nold\n" + end + "\nb\n",
		"a\n" + begin + "\nb\n",
		"a\n" + end + "\nb\n",
		end + "\n" + begin + "\n",
		begin + "\n" + begin + "\n" + end + "\n",
		begin + "\n" + end + "\n" + end + "\n",
		begin + "\n" + end + "\n" + begin + "\n" + end + "\n",
		other + "\n0 1 * * * x\n",
		begin + " \nx\n" + end + "\n",
		"a\n\n\nb\n\n",
	} {
		f.Add(seed)
	}
	job := inventoryJob("/home/dev/my tools/.local/bin/vet")
	f.Fuzz(func(t *testing.T, text string) {
		s, fr, _ := systemdScheduler(t)
		fr.replies["systemctl --user is-system-running"] = reply{missing: true}
		table := fr.crontab(text)
		original := crontabLines(text)
		starts, stops := markerLines(original, begin), markerLines(original, end)

		_, err := s.Install(context.Background(), job)

		paired := len(starts) == len(stops) && len(starts) <= 1 && (len(starts) == 0 || starts[0] < stops[0])
		if !paired {
			require.ErrorIs(t, err, ErrBrokenBlock)
			assert.Equal(t, text, *table)
			return
		}
		require.NoError(t, err)
		kept := original
		if len(starts) == 1 {
			kept = slices.Concat(original[:starts[0]], original[stops[0]+1:])
		}
		lines := crontabLines(*table)
		at := markerLines(lines, begin)
		require.Len(t, at, 1)
		assert.Equal(t, cronBlock(job), lines[at[0]:at[0]+len(cronBlock(job))])
		assert.Equal(t, kept, slices.Concat(lines[:at[0]], lines[at[0]+len(cronBlock(job)):]))

		_, err = s.Remove(context.Background(), job.ID)

		require.NoError(t, err)
		assert.Equal(t, kept, crontabLines(*table))
	})
}

func crontabLines(text string) []string {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func markerLines(lines []string, marker string) []int {
	var at []int
	for i, line := range lines {
		if line == marker {
			at = append(at, i)
		}
	}
	return at
}
