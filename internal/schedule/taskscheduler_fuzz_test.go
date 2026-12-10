package schedule

import (
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// schtasks prints the task in UTF-8 on some versions of Windows and in
// UTF-16 on others, and a person can edit the task. setup status must read
// both encodings the same, and must report the job only for a task that
// runs the program of the job.
func FuzzTaskCheckReadsBothEncodingsTheSame(f *testing.F) {
	for _, seed := range []string{
		wantTask,
		strings.Replace(wantTask, "<Enabled>true</Enabled>\n  </Settings>", "<Enabled>false</Enabled>\n  </Settings>", 1),
		wantTask[:len(wantTask)/2],
		strings.Replace(wantTask, `encoding="UTF-16"`, `encoding="UTF-8"`, 1),
		strings.Replace(wantTask, "endpoint audit", "endpoint audit &amp; more", 1),
		"",
		"<Task/>",
		"<Task><Actions><Exec><Command>a</Command></Exec><Exec><Command>b</Command></Exec></Actions></Task>",
		"<!DOCTYPE t [<!ENTITY x \"y\">]><Task>&x;</Task>",
	} {
		f.Add(seed)
	}
	job := inventoryJob(windowsVet)
	query := `schtasks /Query /TN ` + testTask + ` /XML`
	f.Fuzz(func(t *testing.T, text string) {
		if !utf8.ValidString(text) || strings.ContainsRune(text, 0) || strings.HasPrefix(text, "\ufeff") {
			t.Skip()
		}
		s, fr, _ := windowsScheduler(t)

		fr.replies[query] = reply{stdout: text}
		fromUTF8, errUTF8 := s.Check(context.Background(), job)
		fr.replies[query] = reply{stdout: string(utf16LE(text))}
		fromUTF16, errUTF16 := s.Check(context.Background(), job)

		require.Equal(t, errUTF8 == nil, errUTF16 == nil)
		assert.Equal(t, fromUTF8, fromUTF16)
		if fromUTF8.Installed {
			assert.Contains(t, text, "vet.exe")
		}
	})
}

func utf16LE(s string) []byte {
	out := []byte{0xFF, 0xFE}
	for _, u := range utf16.Encode([]rune(s)) {
		out = binary.LittleEndian.AppendUint16(out, u)
	}
	return out
}
