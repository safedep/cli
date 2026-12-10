package toolrelease

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type tarEntry struct {
	name     string
	typeflag byte
	body     string
	link     string
}

func tarGzOf(t testing.TB, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		size := int64(len(e.body))
		if e.typeflag != tar.TypeReg {
			size = 0
		}
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: e.name, Typeflag: e.typeflag, Linkname: e.link, Size: size, Mode: 0o755}))
		if size > 0 {
			_, err := tw.Write([]byte(e.body))
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

type zipEntry struct {
	name string
	mode fs.FileMode
	body string
}

func zipOf(t testing.TB, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		hdr.SetMode(e.mode)
		w, err := zw.CreateHeader(hdr)
		require.NoError(t, err)
		_, err = w.Write([]byte(e.body))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

// A release archive is signed, but the unpack is the last line before files
// land in the tool cache. An entry name or type that could write outside the
// folder, or a file that expands without bound, fails the whole unpack.
func TestUnpackRefusesAnEntryThatCouldLeaveTheFolder(t *testing.T) {
	tests := []struct {
		name    string
		archive func(t *testing.T) []byte
		file    string
	}{
		{"parent folder in a tar name", func(t *testing.T) []byte {
			return tarGzOf(t, tarEntry{name: "../evil", typeflag: tar.TypeReg, body: "x"})
		}, "a.tar.gz"},
		{"parent folder inside a tar name", func(t *testing.T) []byte {
			return tarGzOf(t, tarEntry{name: "bin/../../evil", typeflag: tar.TypeReg, body: "x"})
		}, "a.tar.gz"},
		{"absolute tar name", func(t *testing.T) []byte {
			return tarGzOf(t, tarEntry{name: "/tmp/evil", typeflag: tar.TypeReg, body: "x"})
		}, "a.tar.gz"},
		{"symbolic link out of the folder", func(t *testing.T) []byte {
			return tarGzOf(t, tarEntry{name: "pmg", typeflag: tar.TypeSymlink, link: "/etc/passwd"})
		}, "a.tar.gz"},
		{"symbolic link then a write through it", func(t *testing.T) []byte {
			return tarGzOf(t,
				tarEntry{name: "dir", typeflag: tar.TypeSymlink, link: ".."},
				tarEntry{name: "dir/evil", typeflag: tar.TypeReg, body: "x"})
		}, "a.tar.gz"},
		{"hard link", func(t *testing.T) []byte {
			return tarGzOf(t, tarEntry{name: "pmg", typeflag: tar.TypeLink, link: "../../etc/passwd"})
		}, "a.tar.gz"},
		{"device", func(t *testing.T) []byte {
			return tarGzOf(t, tarEntry{name: "pmg", typeflag: tar.TypeChar})
		}, "a.tar.gz"},
		{"same name twice", func(t *testing.T) []byte {
			return tarGzOf(t,
				tarEntry{name: "pmg", typeflag: tar.TypeReg, body: "a"},
				tarEntry{name: "pmg", typeflag: tar.TypeReg, body: "b"})
		}, "a.tar.gz"},
		{"names that differ only in case", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{"pmg.exe", 0o644, "a"}, zipEntry{"PMG.exe", 0o644, "b"})
		}, "a.zip"},
		{"backslash in a zip name", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{`..\evil.exe`, 0o644, "x"})
		}, "a.zip"},
		{"drive letter in a zip name", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{"C:/evil.exe", 0o644, "x"})
		}, "a.zip"},
		{"parent folder in a zip name", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{"../evil.exe", 0o644, "x"})
		}, "a.zip"},
		{"symbolic link in a zip", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{"pmg", fs.ModeSymlink | 0o777, "/etc/passwd"})
		}, "a.zip"},
		{"a Windows device name", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{"CON", 0o644, "x"})
		}, "a.zip"},
		{"a Windows device name in lower case with an extension", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{"nul.txt", 0o644, "x"})
		}, "a.zip"},
		{"a Windows device name as a folder", func(t *testing.T) []byte {
			return tarGzOf(t, tarEntry{name: "Com1/pmg", typeflag: tar.TypeReg, body: "x"})
		}, "a.tar.gz"},
		{"a Windows printer port with an extension", func(t *testing.T) []byte {
			return tarGzOf(t, tarEntry{name: "lpt9.tar.gz", typeflag: tar.TypeReg, body: "x"})
		}, "a.tar.gz"},
		{"a trailing dot that Windows removes", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{"pmg.exe", 0o644, "a"}, zipEntry{"pmg.exe.", 0o644, "b"})
		}, "a.zip"},
		{"a trailing space that Windows removes", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{"pmg.exe ", 0o644, "x"})
		}, "a.zip"},
		{"entry larger than the limit", func(t *testing.T) []byte {
			return tarGzOf(t, tarEntry{name: "pmg", typeflag: tar.TypeReg, body: strings.Repeat("x", 65)})
		}, "a.tar.gz"},
		{"zip entry larger than the limit", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{"pmg.exe", 0o644, strings.Repeat("x", 65)})
		}, "a.zip"},
		{"files larger than the total limit", func(t *testing.T) []byte {
			return tarGzOf(t,
				tarEntry{name: "a", typeflag: tar.TypeReg, body: strings.Repeat("x", 60)},
				tarEntry{name: "b", typeflag: tar.TypeReg, body: strings.Repeat("x", 60)})
		}, "a.tar.gz"},
		{"a tar entry larger than what is left of the total limit", func(t *testing.T) []byte {
			return tarGzOf(t,
				tarEntry{name: "a", typeflag: tar.TypeReg, body: strings.Repeat("x", 60)},
				tarEntry{name: "b", typeflag: tar.TypeReg, body: strings.Repeat("x", 50)})
		}, "a.tar.gz"},
		{"a zip entry larger than what is left of the total limit", func(t *testing.T) []byte {
			return zipOf(t, zipEntry{"a", 0o644, strings.Repeat("x", 60)}, zipEntry{"b", 0o644, strings.Repeat("x", 50)})
		}, "a.zip"},
		{"more entries than the limit", func(t *testing.T) []byte {
			var es []tarEntry
			for _, n := range []string{"a", "b", "c", "d", "e"} {
				es = append(es, tarEntry{name: n, typeflag: tar.TypeDir})
			}
			return tarGzOf(t, es...)
		}, "a.tar.gz"},
	}
	limit(t, 64, 100, 4)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			dest := filepath.Join(parent, "dest")
			require.NoError(t, os.Mkdir(dest, 0o700))

			err := unpack(tc.archive(t), tc.file, dest)

			require.ErrorIs(t, err, ErrUnsafeArchive)
			assertOnlyDest(t, parent)
			assert.LessOrEqual(t, bytesIn(t, dest), maxTotalBytes, "a refused archive never fills the disk beyond the total limit")
		})
	}
}

// The limits are inclusive: a release whose files fill them exactly must
// install.
func TestUnpackTakesFilesThatFillTheLimitsExactly(t *testing.T) {
	limit(t, 64, 100, 4)
	tests := []struct {
		name    string
		archive []byte
		file    string
	}{
		{"tar.gz", tarGzOf(t,
			tarEntry{name: "a", typeflag: tar.TypeReg, body: strings.Repeat("x", 64)},
			tarEntry{name: "b", typeflag: tar.TypeReg, body: strings.Repeat("y", 36)}), "a.tar.gz"},
		{"zip", zipOf(t, zipEntry{"a", 0o644, strings.Repeat("x", 64)}, zipEntry{"b", 0o644, strings.Repeat("y", 36)}), "a.zip"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dest := t.TempDir()

			require.NoError(t, unpack(tc.archive, tc.file, dest))

			got, err := os.ReadFile(filepath.Join(dest, "b"))
			require.NoError(t, err)
			assert.Equal(t, strings.Repeat("y", 36), string(got))
			assert.Equal(t, int64(100), bytesIn(t, dest))
		})
	}
}

// The tar reader stops at the end of the tar, before the gzip trailer. The
// signed digest covers the published bytes, but a damaged archive under that
// digest must still fail, and the bytes after the tar must stay bounded.
func TestUnpackReadsTheGzipStreamToItsEnd(t *testing.T) {
	gzipOf := func(t *testing.T, tail int) []byte {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: "pmg", Typeflag: tar.TypeReg, Size: 3, Mode: 0o755}))
		_, err := tw.Write([]byte("bin"))
		require.NoError(t, err)
		require.NoError(t, tw.Close())
		_, err = gz.Write(make([]byte, tail))
		require.NoError(t, err)
		require.NoError(t, gz.Close())
		return buf.Bytes()
	}

	t.Run("a damaged checksum in the gzip trailer", func(t *testing.T) {
		archive := gzipOf(t, 0)
		archive[len(archive)-8] ^= 0xff

		err := unpack(archive, "a.tar.gz", t.TempDir())

		assert.ErrorIs(t, err, gzip.ErrChecksum)
	})

	t.Run("padding of a tar record after the end of the tar", func(t *testing.T) {
		require.NoError(t, unpack(gzipOf(t, 10240), "a.tar.gz", t.TempDir()))
	})

	t.Run("more data after the end of the tar than the limit", func(t *testing.T) {
		err := unpack(gzipOf(t, 2<<20), "a.tar.gz", t.TempDir())

		assert.ErrorIs(t, err, ErrUnsafeArchive)
	})
}

func bytesIn(t testing.TB, dir string) int64 {
	t.Helper()
	var total int64
	require.NoError(t, filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	}))
	return total
}

func TestUnpackWritesTheFilesAndFoldersOfBothFormats(t *testing.T) {
	tests := []struct {
		name    string
		archive []byte
		file    string
	}{
		{"tar.gz", tarGzOf(t,
			tarEntry{name: "completions/", typeflag: tar.TypeDir},
			tarEntry{name: "completions/pmg.bash", typeflag: tar.TypeReg, body: "complete"},
			tarEntry{name: "console.txt", typeflag: tar.TypeReg, body: "not a device"},
			tarEntry{name: "com10", typeflag: tar.TypeReg, body: "not a device"},
			tarEntry{name: "pmg", typeflag: tar.TypeReg, body: "bin"}), "pmg_Linux_x86_64.tar.gz"},
		{"zip", zipOf(t,
			zipEntry{"completions/", fs.ModeDir | 0o755, ""},
			zipEntry{"completions/pmg.bash", 0o644, "complete"},
			zipEntry{"pmg", 0o755, "bin"}), "pmg_Windows_x86_64.zip"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dest := t.TempDir()

			require.NoError(t, unpack(tc.archive, tc.file, dest))

			got, err := os.ReadFile(filepath.Join(dest, "pmg"))
			require.NoError(t, err)
			assert.Equal(t, "bin", string(got))
			got, err = os.ReadFile(filepath.Join(dest, "completions", "pmg.bash"))
			require.NoError(t, err)
			assert.Equal(t, "complete", string(got))
		})
	}
	assert.Error(t, unpack([]byte("x"), "pmg.tar.xz", t.TempDir()), "an unknown format")
}

// limit lowers the unpack limits for one test.
func limit(t testing.TB, entry, total int64, entries int) {
	oldEntry, oldTotal, oldEntries := maxEntryBytes, maxTotalBytes, maxEntries
	maxEntryBytes, maxTotalBytes, maxEntries = entry, total, entries
	t.Cleanup(func() { maxEntryBytes, maxTotalBytes, maxEntries = oldEntry, oldTotal, oldEntries })
}

// assertOnlyDest checks that parent holds only the folder dest, and that
// nothing in dest is a link.
func assertOnlyDest(t testing.TB, parent string) {
	t.Helper()
	top, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Len(t, top, 1)
	assert.Equal(t, "dest", top[0].Name())
	require.NoError(t, filepath.WalkDir(filepath.Join(parent, "dest"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		assert.True(t, d.IsDir() || d.Type().IsRegular(), "%s is not a file or a folder", p)
		return nil
	}))
}

// FuzzUnpack checks that no archive, valid or hostile, writes outside the
// folder or leaves a link in it, and that the files on disk stay within the
// total limit, also when the unpack fails.
func FuzzUnpack(f *testing.F) {
	seeds := []struct {
		archive []byte
		zip     bool
	}{
		{tarGzOf(f, tarEntry{name: "pmg", typeflag: tar.TypeReg, body: "bin"}, tarEntry{name: "doc/", typeflag: tar.TypeDir}), false},
		{tarGzOf(f, tarEntry{name: "../evil", typeflag: tar.TypeReg, body: "x"}), false},
		{tarGzOf(f, tarEntry{name: "/abs", typeflag: tar.TypeReg, body: "x"}), false},
		{tarGzOf(f, tarEntry{name: "l", typeflag: tar.TypeSymlink, link: ".."}, tarEntry{name: "l/x", typeflag: tar.TypeReg, body: "x"}), false},
		{tarGzOf(f, tarEntry{name: "h", typeflag: tar.TypeLink, link: "/etc/passwd"}), false},
		{tarGzOf(f, tarEntry{name: "a", typeflag: tar.TypeReg, body: "x"}, tarEntry{name: "a/b", typeflag: tar.TypeReg, body: "y"}), false},
		{tarGzOf(f, tarEntry{name: "big", typeflag: tar.TypeReg, body: strings.Repeat("x", 300)}), false},
		{zipOf(f, zipEntry{"pmg.exe", 0o644, "bin"}, zipEntry{"doc/", fs.ModeDir | 0o755, ""}), true},
		{zipOf(f, zipEntry{`..\evil`, 0o644, "x"}), true},
		{zipOf(f, zipEntry{"l", fs.ModeSymlink | 0o777, ".."}), true},
		{zipOf(f, zipEntry{"A", 0o644, "x"}, zipEntry{"a", 0o644, "y"}), true},
		{[]byte("not an archive"), false},
		{[]byte("not an archive"), true},
	}
	for _, s := range seeds {
		f.Add(s.archive, s.zip)
	}
	limit(f, 256, 512, 16)
	f.Fuzz(func(t *testing.T, archive []byte, isZip bool) {
		name := "a.tar.gz"
		if isZip {
			name = "a.zip"
		}
		parent := t.TempDir()
		dest := filepath.Join(parent, "dest")
		require.NoError(t, os.Mkdir(dest, 0o700))

		err := unpack(archive, name, dest)

		assertOnlyDest(t, parent)
		assert.LessOrEqual(t, bytesIn(t, dest), maxTotalBytes, "also when the unpack fails: %v", err)
	})
}
