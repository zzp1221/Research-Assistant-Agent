package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBundledInstallDirRequiresBothChildExecutables(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "ResearchAssistant.exe")
	if err := os.WriteFile(filepath.Join(dir, "backend.exe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sandboxPath := filepath.Join(dir, "sandbox.exe")
	if err := os.Mkdir(sandboxPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := bundledInstallDir(executable); got != "" {
		t.Fatalf("directory named sandbox.exe counted as an executable: %q", got)
	}
	if err := os.Remove(sandboxPath); err != nil {
		t.Fatal(err)
	}
	if got := bundledInstallDir(executable); got != "" {
		t.Fatalf("partial bundle returned an install directory: %q", got)
	}
	if err := os.WriteFile(sandboxPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := bundledInstallDir(executable); got != dir {
		t.Fatalf("bundled install directory = %q, want %q", got, dir)
	}
}

func TestInstallDirKeepsOverrideAndDevelopmentFallback(t *testing.T) {
	localAppData := t.TempDir()
	t.Setenv("LOCALAPPDATA", localAppData)
	t.Setenv("RA_INSTALL_DIR", "")
	defaultDir := filepath.Join(localAppData, "Programs", "ResearchAssistant")
	if got := InstallDir(); got != defaultDir {
		t.Fatalf("development install directory = %q, want %q", got, defaultDir)
	}
	override := filepath.Join(localAppData, "alternate bundle")
	t.Setenv("RA_INSTALL_DIR", " "+override+" ")
	if got := InstallDir(); got != override {
		t.Fatalf("configured install directory = %q, want %q", got, override)
	}
}
