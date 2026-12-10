//go:build !windows

package settings

import "os"

// NewSecretStore returns an unsupported store outside Windows.
func NewSecretStore(string) SecretStore {
	return &unsupportedSecretStore{}
}

type unsupportedSecretStore struct{}

func (s *unsupportedSecretStore) Save(string, []byte) error   { return ErrSecretStoreUnsupported }
func (s *unsupportedSecretStore) Load(string) ([]byte, error) { return nil, ErrSecretStoreUnsupported }
func (s *unsupportedSecretStore) Delete(string) error         { return ErrSecretStoreUnsupported }

func protectDesktopCookieKey(value []byte) ([]byte, error)   { return value, nil }
func unprotectDesktopCookieKey(value []byte) ([]byte, error) { return value, nil }
func installDesktopCookieKey(src, dst string) error          { return os.Link(src, dst) }
