// Package paths resolves per-user desktop directories.
package paths

import (
	"os"
	"path/filepath"
	"strings"
)

// InstallDir locates the desktop child executables.
func InstallDir() string {
	if configured := strings.TrimSpace(os.Getenv("RA_INSTALL_DIR")); configured != "" {
		return filepath.Clean(configured)
	}
	if executable, err := os.Executable(); err == nil {
		if bundledDir := bundledInstallDir(executable); bundledDir != "" {
			return bundledDir
		}
	}
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		if dir, err := os.UserConfigDir(); err == nil {
			base = dir
		} else {
			base = "."
		}
	}
	return filepath.Join(base, "Programs", "ResearchAssistant")
}

func bundledInstallDir(executable string) string {
	dir := filepath.Dir(executable)
	for _, name := range []string{"backend.exe", "sandbox.exe"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() {
			return ""
		}
	}
	return dir
}

// DataDir is the writable application data directory.
func DataDir() string {
	if configured := strings.TrimSpace(os.Getenv("APP_DATA_DIR")); configured != "" {
		return filepath.Clean(configured)
	}
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		if dir, err := os.UserConfigDir(); err == nil {
			base = dir
		} else {
			base = "."
		}
	}
	return filepath.Join(base, "ResearchAssistant")
}

// LogDir is DataDir/logs unless LOG_DIR overrides it.
func LogDir() string {
	if configured := strings.TrimSpace(os.Getenv("LOG_DIR")); configured != "" {
		return filepath.Clean(configured)
	}
	return filepath.Join(DataDir(), "logs")
}

// Ensure creates a directory with 0755 permissions.
func Ensure(dir string) error { return os.MkdirAll(dir, 0o755) }
