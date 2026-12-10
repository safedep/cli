package toolrelease

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The limits stop an archive that expands far beyond its size. The binary
// of each tool is below 200 MiB. Tests lower them.
var (
	maxEntryBytes int64 = 512 << 20
	maxTotalBytes int64 = 1 << 30
	maxEntries          = 1000
)

// maxTarTailBytes bounds the bytes after the end of a tar. GNU tar pads an
// archive to a record of 10 KiB.
const maxTarTailBytes = 1 << 20

// ErrUnsafeArchive is returned for an archive entry that could write outside
// the folder, an entry that is not a file or a folder, and an archive that
// expands beyond the limits.
var ErrUnsafeArchive = errors.New("toolrelease: unsafe archive")

// segmentPattern is one part of an entry name. It admits no separator, no
// drive letter and no control character, so the name means the same path
// on every OS.
var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)

// windowsDevice matches the base of a name that Windows opens as a device,
// such as CON or nul.txt, in any case.
var windowsDevice = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])$`)

// validSegment reports whether name is one part of a path that means the
// same file on every OS. Windows removes a trailing dot or space, so
// "pmg." and "pmg" are one file there. It opens a device name, with any
// extension, as the device.
func validSegment(name string) bool {
	if name == "." || name == ".." || !segmentPattern.MatchString(name) {
		return false
	}
	if strings.HasSuffix(name, ".") {
		return false
	}
	base, _, _ := strings.Cut(name, ".")
	return !windowsDevice.MatchString(base)
}

// unpack writes the files and folders of an archive into dest, an empty
// folder that only the CLI writes. name is the file name of the archive and
// selects the format. A link of any kind is refused: a release archive
// holds none, and toolcache places regular files only.
func unpack(archive []byte, name, dest string) error {
	u := &unpacker{dest: dest, seen: map[string]bool{}}
	switch {
	case strings.HasSuffix(name, ".tar.gz"):
		return u.tarGz(archive)
	case strings.HasSuffix(name, ".zip"):
		return u.zip(archive)
	}
	return fmt.Errorf("toolrelease: %s: unknown archive format", name)
}

type unpacker struct {
	dest    string
	seen    map[string]bool
	total   int64
	entries int
}

func (u *unpacker) tarGz(archive []byte) error {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("toolrelease: read the archive: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return readTail(gz)
		}
		if err != nil {
			return fmt.Errorf("toolrelease: read the archive: %w", err)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = u.dir(hdr.Name)
		case tar.TypeReg:
			err = u.file(hdr.Name, hdr.Size, tr)
		default:
			err = fmt.Errorf("%w: %s has the tar type %q", ErrUnsafeArchive, printable(hdr.Name), hdr.Typeflag)
		}
		if err != nil {
			return err
		}
	}
}

// readTail reads the gzip stream to its end after the end of the tar. The
// gzip reader checks the CRC and the size of the trailer only at the end,
// so a damaged archive would pass without this read.
func readTail(gz io.Reader) error {
	n, err := io.Copy(io.Discard, io.LimitReader(gz, maxTarTailBytes+1))
	if err != nil {
		return fmt.Errorf("toolrelease: read the archive: %w", err)
	}
	if n > maxTarTailBytes {
		return fmt.Errorf("%w: more than %d bytes after the end of the tar", ErrUnsafeArchive, maxTarTailBytes)
	}
	return nil
}

func (u *unpacker) zip(archive []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return fmt.Errorf("toolrelease: read the archive: %w", err)
	}
	for _, f := range zr.File {
		mode := f.Mode()
		switch {
		case mode.IsDir():
			err = u.dir(f.Name)
		case mode.IsRegular():
			err = u.zipFile(f)
		default:
			err = fmt.Errorf("%w: %s has the mode %s", ErrUnsafeArchive, printable(f.Name), mode)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (u *unpacker) zipFile(f *zip.File) error {
	r, err := f.Open()
	if err != nil {
		return fmt.Errorf("toolrelease: read %s: %w", printable(f.Name), err)
	}
	defer func() { _ = r.Close() }()
	// The size in a zip header can be false, so file counts the bytes that
	// it reads.
	return u.file(f.Name, 0, r)
}

// entry checks the name and the count of one entry and returns its path in
// dest. Two names that differ only in case are one entry, because the file
// systems of macOS and Windows fold case.
func (u *unpacker) entry(name string) (string, error) {
	u.entries++
	if u.entries > maxEntries {
		return "", fmt.Errorf("%w: more than %d entries", ErrUnsafeArchive, maxEntries)
	}
	parts := strings.Split(strings.TrimSuffix(name, "/"), "/")
	for _, p := range parts {
		if !validSegment(p) {
			return "", fmt.Errorf("%w: entry name %s", ErrUnsafeArchive, printable(name))
		}
	}
	key := strings.ToLower(strings.Join(parts, "/"))
	if u.seen[key] {
		return "", fmt.Errorf("%w: %s appears twice", ErrUnsafeArchive, printable(name))
	}
	u.seen[key] = true
	rel := filepath.Join(parts...)
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%w: entry name %s", ErrUnsafeArchive, printable(name))
	}
	return filepath.Join(u.dest, rel), nil
}

func (u *unpacker) dir(name string) error {
	path, err := u.entry(name)
	if err != nil {
		return err
	}
	return os.MkdirAll(path, 0o700)
}

// file writes one regular file. O_EXCL fails on any existing path, and the
// archive makes no link, so no write leaves dest. size is the size of a tar
// header, checked before the write. The copy counts the bytes in any case,
// and it writes no byte beyond the limit of the entry or the bytes that are
// left of the total limit.
func (u *unpacker) file(name string, size int64, r io.Reader) error {
	path, err := u.entry(name)
	if err != nil {
		return err
	}
	if size > maxEntryBytes {
		return fmt.Errorf("%w: %s is larger than %d bytes", ErrUnsafeArchive, printable(name), maxEntryBytes)
	}
	left := maxTotalBytes - u.total
	if size > left {
		return fmt.Errorf("%w: the files are larger than %d bytes", ErrUnsafeArchive, maxTotalBytes)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, min(maxEntryBytes, left)))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("toolrelease: write %s: %w", printable(name), err)
	}
	u.total += n
	// One more byte tells a file at the limit from a larger one.
	var extra [1]byte
	_, err = io.ReadFull(r, extra[:])
	switch {
	case err == nil && n == maxEntryBytes:
		return fmt.Errorf("%w: %s is larger than %d bytes", ErrUnsafeArchive, printable(name), maxEntryBytes)
	case err == nil:
		return fmt.Errorf("%w: the files are larger than %d bytes", ErrUnsafeArchive, maxTotalBytes)
	case !errors.Is(err, io.EOF):
		return fmt.Errorf("toolrelease: read %s: %w", printable(name), err)
	}
	return nil
}

// printable quotes an entry name, so a control character in it cannot
// change the terminal.
func printable(name string) string {
	return fmt.Sprintf("%q", name)
}
