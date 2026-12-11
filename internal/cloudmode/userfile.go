package cloudmode

import (
	"errors"
	"fmt"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/keychain"
	"github.com/safedep/dry/log"
	"github.com/safedep/dry/usefulerror"
)

// CodeInvalidUserCloudFile is the issue code of a user cloud file that
// exists and is not valid.
const CodeInvalidUserCloudFile = "INVALID_USER_CLOUD_FILE"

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

// CheckKeyStorage returns where a credential store of the CLI keeps the
// shared credential. A user cloud file with key_storage file opens only the
// plaintext file. Otherwise the OS keychain opens, and the plaintext file
// only when the OS keychain is not available and the person allowed the
// insecure fallback. dry makes the same choice when it opens the store. With
// no OS keychain and no fallback, it returns a *NoKeychainError.
//
// The user cloud file must record this value. pmg and vet open the store
// with no fallback of their own, so a file that says keychain while the key
// is in the plaintext file hides the key from them.
func CheckKeyStorage(insecureFallback bool) (cloud.KeyStorage, error) {
	storage, err := cloud.ReadKeyStorage()
	if err != nil {
		return "", UserCloudFileError(err)
	}
	if storage == cloud.KeyStorageFile || osKeychainAvailable() {
		return storage, nil
	}
	if !insecureFallback {
		return "", &NoKeychainError{}
	}
	return cloud.KeyStorageFile, nil
}

// WriteUserCloudFile records the tenant and the key storage in the user
// cloud file through cloud.WriteUserCloudFile, so that the mode of the
// machine is user and every SafeDep tool finds the tenant and the
// credential. storage is where the sign-in saved the credential, from
// CheckKeyStorage.
//
// It refuses with a *ManagedEndpointError on a managed endpoint before the
// write. dry does not check the mode of the machine, and a user cloud file
// must not link a managed endpoint.
func WriteUserCloudFile(tenant string, storage cloud.KeyStorage) error {
	if err := CheckUserScope(); err != nil {
		return err
	}
	return UserCloudFileError(cloud.WriteUserCloudFile(tenant, storage))
}

// WriteUserCloudEndpointID records the endpoint id in the user cloud file
// through cloud.WriteUserCloudEndpointID, so that every SafeDep tool of the
// user names the same endpoint. It refuses on a managed endpoint, as
// WriteUserCloudFile does.
func WriteUserCloudEndpointID(id string) error {
	if err := CheckUserScope(); err != nil {
		return err
	}
	return UserCloudFileError(cloud.WriteUserCloudEndpointID(id))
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
