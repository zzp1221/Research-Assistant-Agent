package settings

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

// DesktopCookieSecret is independent from the rotating API and sandbox tokens.
// On Windows its file is protected by the current user's DPAPI.
func DesktopCookieSecret(dataDir string) (string, error) {
	path := filepath.Join(dataDir, "desktop-cookie-key")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		raw, err = createDesktopCookieKey(path)
	}
	if err != nil {
		return "", err
	}
	key, err := unprotectDesktopCookieKey(raw)
	if err != nil {
		return "", err
	}
	if len(key) != 32 {
		return "", fmt.Errorf("invalid desktop cookie signing key")
	}
	return hex.EncodeToString(key), nil
}

func createDesktopCookieKey(path string) ([]byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	raw, err := protectDesktopCookieKey(key)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(dir, ".desktop-cookie-key-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(raw)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if closeErr := file.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		return nil, writeErr
	}
	if err := installDesktopCookieKey(file.Name(), path); err != nil {
		// A concurrent first launch may already have installed its complete key.
		if existing, readErr := os.ReadFile(path); readErr == nil {
			return existing, nil
		}
		return nil, err
	}
	return raw, nil
}
