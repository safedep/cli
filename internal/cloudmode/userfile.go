package cloudmode

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	goccy "github.com/goccy/go-yaml"
	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/keychain"
	"github.com/safedep/dry/log"
	"github.com/safedep/dry/safefile"
	"github.com/safedep/dry/usefulerror"
	"go.yaml.in/yaml/v3"
)

// CodeInvalidUserCloudFile is the issue code of a user cloud file that
// exists and is not valid.
const CodeInvalidUserCloudFile = "INVALID_USER_CLOUD_FILE"

const (
	// maxUserCloudFileSize is the read limit of dry for the same file.
	maxUserCloudFileSize = 1 << 20

	userCloudFileHeader = "The SafeDep CLI writes this file. Do not edit it."
)

// toolKeys holds the keys of the user cloud file that the SafeDep tools
// read. dry reads the file only from its path, so the writer decodes the
// new content with the YAML decoder of dry before the write replaces the
// file.
type toolKeys struct {
	Cloud struct {
		Tenant     string `yaml:"tenant"`
		KeyStorage string `yaml:"key_storage"`
	} `yaml:"cloud"`
}

// osKeychainAvailable reports whether the OS keychain opens. It is a
// variable so that tests can stand in for the OS keychain.
var osKeychainAvailable = func() bool {
	kc, err := keychain.New(keychain.Config{AppName: cloud.DefaultAppName})
	if err != nil {
		log.Debugf("cloudmode: the OS keychain is not available: %v", err)
		return false
	}
	if err := kc.Close(); err != nil {
		log.Warnf("cloudmode: close the OS keychain: %v", err)
	}
	return true
}

// KeyStorageInUse returns where a credential store of the CLI keeps the
// shared credential now. A user cloud file with key_storage file opens only
// the plaintext file. Otherwise the OS keychain opens, and the plaintext
// file only when the OS keychain is not available and the person allowed
// the insecure fallback. dry makes the same choice when it opens the store.
//
// The user cloud file must record this value. pmg and vet open the store
// with no fallback of their own, so a file that says keychain while the key
// is in the plaintext file hides the key from them.
func KeyStorageInUse(insecureFallback bool) (cloud.KeyStorage, error) {
	storage, err := cloud.ReadKeyStorage()
	if err != nil {
		return "", UserCloudFileError(err)
	}
	if storage == cloud.KeyStorageFile || !insecureFallback || osKeychainAvailable() {
		return storage, nil
	}
	return cloud.KeyStorageFile, nil
}

// WriteUserCloudFile sets cloud.tenant and cloud.key_storage in the user
// cloud file, so that the mode of the machine is user and every SafeDep
// tool finds the tenant and the credential. storage is where the sign-in
// saved the credential, from KeyStorageInUse. The write keeps every other
// key and the version of the file, because setup records more keys there.
// A new file gets version 1.
//
// It refuses with a *ManagedEndpointError on a managed endpoint, and it does
// not replace a user cloud file that is not valid: a guess at its content
// can hide the credential that the user saved.
//
// dry reads the user cloud file and has no writer. This function is the one
// writer of the CLI.
func WriteUserCloudFile(tenant string, storage cloud.KeyStorage) error {
	if tenant == "" {
		return errors.New("cloudmode: no tenant for the user cloud file")
	}
	if storage != cloud.KeyStorageKeychain && storage != cloud.KeyStorageFile {
		return fmt.Errorf("cloudmode: unknown key storage %q", storage)
	}
	if err := CheckUserScope(); err != nil {
		return err
	}

	current, err := cloud.ReadUserCloudFile()
	if err != nil {
		return UserCloudFileError(err)
	}
	path := current.Path
	if path == "" {
		if _, err := cloud.UserCloudFilePath(); err != nil {
			return err
		}
		return errors.New("cloudmode: no path for the user cloud file")
	}
	existing, err := readLimited(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return invalidUserCloudFile(path, err)
	}

	data, err := setTenant(existing, tenant, storage)
	if err != nil {
		return invalidUserCloudFile(path, err)
	}
	if err := checkToolsRead(data, tenant, storage); err != nil {
		return invalidUserCloudFile(path, err)
	}

	if _, err := safefile.MkdirPrivate(filepath.Dir(path)); err != nil {
		return fmt.Errorf("cloudmode: create the folder of %s: %w", path, err)
	}
	if err := safefile.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("cloudmode: write %s: %w", path, err)
	}
	return nil
}

// checkToolsRead returns an error unless the tools read tenant and storage
// from data. The edit of setTenant is valid YAML for the encoder of the CLI,
// but an alias can lose its anchor, and the decoder of dry drops every
// field of a file with a key such as 00. pmg and vet would then miss the
// credential, so the CLI keeps the old file and names it.
func checkToolsRead(data []byte, tenant string, storage cloud.KeyStorage) error {
	if len(data) > maxUserCloudFileSize {
		return fmt.Errorf("the new file is larger than %d bytes", maxUserCloudFileSize)
	}
	var f toolKeys
	if err := goccy.Unmarshal(data, &f); err != nil {
		return toolsReadFault(err)
	}
	if f.Cloud.Tenant != tenant || f.Cloud.KeyStorage != string(storage) {
		return errors.New("the SafeDep tools do not read the new tenant and key_storage from the new file")
	}
	return nil
}

// toolsReadFault returns the error of new content that the decoder of dry
// refuses. It gives the line and the column of the fault, as dry does, and
// drops the text of the decoder. That text quotes lines of the file, and a
// person can paste an API key into the file.
func toolsReadFault(err error) error {
	var yerr goccy.Error
	if errors.As(err, &yerr) {
		if tok := yerr.GetToken(); tok != nil && tok.Position != nil {
			return fmt.Errorf("the SafeDep tools cannot read the new file at line %d, column %d",
				tok.Position.Line, tok.Position.Column)
		}
	}
	return errors.New("the SafeDep tools cannot read the new file")
}

// yamlLine matches the line that the YAML library of the edit puts at the
// start of a syntax error.
var yamlLine = regexp.MustCompile(`^yaml: line (\d+):`)

// editFault returns the error of a file that the edit cannot parse. It
// gives the line when the YAML library names one, and drops the rest of
// its text. That text can name an anchor or a tag of the file, and a person
// can paste an API key into the file.
func editFault(err error) error {
	if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
		return fmt.Errorf("the edit cannot parse the file at line %s", m[1])
	}
	return errors.New("the edit cannot parse the file")
}

// setTenant returns the YAML document with cloud.tenant and
// cloud.key_storage set. An empty document becomes a new file with
// version 1. Every other key and comment stays. A file with a second
// document is an error, because the edit keeps only the first.
func setTenant(existing []byte, tenant string, storage cloud.KeyStorage) ([]byte, error) {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(existing))
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, editFault(err)
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, editFault(err)
		}
		return nil, errors.New("the file has more than one YAML document")
	}
	if doc.Kind == 0 {
		doc = yaml.Node{
			Kind:        yaml.DocumentNode,
			HeadComment: userCloudFileHeader,
			Content:     []*yaml.Node{{Kind: yaml.MappingNode}},
		}
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("the file is not a YAML mapping")
	}
	root := doc.Content[0]
	if mappingValue(root, "version") == nil {
		setScalar(root, "version", "!!int", "1")
	}
	cloudNode := mappingValue(root, "cloud")
	if cloudNode == nil {
		cloudNode = &yaml.Node{Kind: yaml.MappingNode}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "cloud"}, cloudNode)
	}
	if cloudNode.Kind != yaml.MappingNode {
		return nil, errors.New("cloud is not a YAML mapping")
	}
	setScalar(cloudNode, "tenant", "!!str", tenant)
	setScalar(cloudNode, "key_storage", "!!str", string(storage))

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	// The tree holds the content of the file, so the error of the encoder
	// can quote it. The fixed text keeps that content out of the error.
	if err := errors.Join(enc.Encode(&doc), enc.Close()); err != nil {
		return nil, errors.New("the edit cannot encode the file")
	}
	return buf.Bytes(), nil
}

func mappingValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func setScalar(m *yaml.Node, key, tag, value string) {
	if v := mappingValue(m, key); v != nil {
		*v = yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value, HeadComment: v.HeadComment, LineComment: v.LineComment}
		return
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value})
}

func invalidUserCloudFile(path string, err error) error {
	return UserCloudFileError(fmt.Errorf("%w: %s: %w", cloud.ErrInvalidUserCloudFile, path, err))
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

// readLimited reads a regular file of at most maxUserCloudFileSize bytes,
// for the edit of the writer. dry checks the file just before, but the path
// can change between that check and this read. The stat before the open
// keeps a FIFO at the path from blocking the command. The file belongs to
// the user, so a symlink is followed, as dry does.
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
