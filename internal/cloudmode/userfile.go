package cloudmode

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/log"
	"github.com/safedep/dry/safefile"
	"github.com/safedep/dry/usefulerror"
	"go.yaml.in/yaml/v3"
)

// CodeInvalidUserCloudFile is the issue code of a user cloud file that
// exists and is not valid.
const CodeInvalidUserCloudFile = "INVALID_USER_CLOUD_FILE"

const (
	userCloudFileVersion = 1

	// maxUserCloudFileSize is the read limit of dry for the same file.
	maxUserCloudFileSize = 1 << 20

	userCloudFileHeader = "# The SafeDep CLI writes this file. Do not edit it.\n"
)

// userCloudFile is the user cloud file. dry reads cloud.key_storage. The
// CLI reads and writes the tenant.
type userCloudFile struct {
	Version int `yaml:"version"`
	Cloud   struct {
		Tenant     string           `yaml:"tenant,omitempty"`
		KeyStorage cloud.KeyStorage `yaml:"key_storage,omitempty"`
	} `yaml:"cloud"`
}

// WriteUserCloudFile writes the tenant to the user cloud file, so that the
// mode of the machine is user and every SafeDep tool finds the tenant. It
// keeps cloud.key_storage of the file, because the credential stays where
// the sign-in saved it.
//
// It refuses with a *ManagedEndpointError on a managed endpoint, and it does
// not replace a user cloud file that is not valid: a guess at its key
// storage can hide the credential that the user saved.
//
// dry reads the user cloud file and has no writer. This function is the one
// writer of the CLI.
func WriteUserCloudFile(tenant string) error {
	if tenant == "" {
		return errors.New("cloudmode: no tenant for the user cloud file")
	}
	if err := CheckUserScope(); err != nil {
		return err
	}

	path, err := cloud.UserCloudFilePath()
	if err != nil {
		return err
	}
	storage, err := cloud.ReadKeyStorage()
	if err != nil {
		return UserCloudFileError(err)
	}

	f := userCloudFile{Version: userCloudFileVersion}
	f.Cloud.Tenant = tenant
	f.Cloud.KeyStorage = storage
	var buf bytes.Buffer
	buf.WriteString(userCloudFileHeader)
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := errors.Join(enc.Encode(&f), enc.Close()); err != nil {
		return fmt.Errorf("cloudmode: encode the user cloud file: %w", err)
	}

	if _, err := safefile.MkdirPrivate(filepath.Dir(path)); err != nil {
		return fmt.Errorf("cloudmode: create the folder of %s: %w", path, err)
	}
	if err := safefile.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		return fmt.Errorf("cloudmode: write %s: %w", path, err)
	}
	return nil
}

// UserCloudFileError returns err as an error that names the user cloud file
// and tells the person how to fix it, when err wraps
// cloud.ErrInvalidUserCloudFile. errors.Is still matches. Other errors come
// back unchanged. A broken file is a setup error, so a caller must not show
// it as a missing sign-in.
func UserCloudFileError(err error) error {
	if !errors.Is(err, cloud.ErrInvalidUserCloudFile) {
		return err
	}
	path, perr := cloud.UserCloudFilePath()
	if perr != nil {
		path = "the user cloud file"
	}
	return usefulerror.NewUsefulError().
		WithCode(CodeInvalidUserCloudFile).
		WithHumanError(fmt.Sprintf("The SafeDep user cloud file %s is not valid", path)).
		WithHelp(fmt.Sprintf("Fix or remove %s, then run the command again", path)).
		Wrap(err)
}

// readUserCloudFile returns the user cloud file and its path, or a nil file
// when it does not exist. dry checks the file first, so a file that the
// tools refuse is an error here too.
func readUserCloudFile() (*userCloudFile, string, error) {
	path, err := cloud.UserCloudFilePath()
	if err != nil {
		// dry reads no user cloud file in this case either.
		log.Warnf("cloudmode: no user cloud file can exist: %v", err)
		return nil, "", nil
	}
	if _, err := cloud.ReadKeyStorage(); err != nil {
		return nil, path, UserCloudFileError(err)
	}

	data, err := readLimited(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, path, nil
	}
	if err != nil {
		return nil, path, UserCloudFileError(fmt.Errorf("%w: %s: %w", cloud.ErrInvalidUserCloudFile, path, err))
	}

	var f userCloudFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, path, UserCloudFileError(fmt.Errorf("%w: %s: %w", cloud.ErrInvalidUserCloudFile, path, err))
	}
	return &f, path, nil
}

// readLimited reads a regular file of at most maxUserCloudFileSize bytes.
// The stat before the open keeps a FIFO at the path from blocking the
// command. The file belongs to the user, so a symlink is followed, as dry
// does.
func readLimited(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	data, rerr := io.ReadAll(io.LimitReader(fh, maxUserCloudFileSize+1))
	if err := errors.Join(rerr, fh.Close()); err != nil {
		return nil, err
	}
	if len(data) > maxUserCloudFileSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxUserCloudFileSize)
	}
	return data, nil
}
