package settings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMemorySecretStore(t *testing.T) {
	store := NewMemorySecretStore()
	if err := store.Save("default", []byte("sk-test")); err != nil {
		t.Fatal(err)
	}
	value, err := store.Load("default")
	if err != nil || string(value) != "sk-test" {
		t.Fatalf("Load = %q, %v", value, err)
	}
	if err := store.Delete("default"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("default"); err == nil {
		t.Fatalf("expected missing secret after delete")
	}
}

func TestDesktopCookieSecretPersistsAndRejectsCorruption(t *testing.T) {
	dir := t.TempDir()
	first, err := DesktopCookieSecret(dir)
	if err != nil || len(first) != 64 {
		t.Fatalf("create desktop cookie key: %v", err)
	}
	second, err := DesktopCookieSecret(dir)
	if err != nil || first != second {
		t.Fatalf("reload desktop cookie key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "desktop-cookie-key"), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DesktopCookieSecret(dir); err == nil {
		t.Fatal("corrupt desktop cookie key was silently replaced")
	}
}
