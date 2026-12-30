//go:build linux || darwin

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"srvx"
)

const configHelp = "TOML file (default: search XDG config directories for srvx/srvx.toml)"
const dataHelp = "private data directory (default: $XDG_DATA_HOME/srvx)"

func instanceDir() (string, error) {
	return fmt.Sprintf("/tmp/srvxd-%d", os.Geteuid()), nil
}

func applyDefaults(cfg *srvx.Config) error {
	if cfg.DataDir != "" {
		return nil
	}
	base, err := xdgHome("XDG_DATA_HOME", ".local/share")
	if err != nil {
		return err
	}
	cfg.DataDir = filepath.Join(base, "srvx")
	if old, err := os.UserConfigDir(); err == nil && filepath.IsAbs(old) {
		cfg.LegacyDataDir = filepath.Join(old, "srvx")
	}
	if runtime := os.Getenv("XDG_RUNTIME_DIR"); cfg.Endpoint == "" && filepath.IsAbs(runtime) {
		cfg.Endpoint = filepath.Join(runtime, "srvx.sock")
	}
	return nil
}

func xdgHome(key, fallback string) (string, error) {
	if value := os.Getenv(key); filepath.IsAbs(value) {
		return value, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", fmt.Errorf("set %s or HOME to an absolute path", key)
	}
	return filepath.Join(home, fallback), nil
}

func configDirs() ([]string, error) {
	user, err := xdgHome("XDG_CONFIG_HOME", ".config")
	if err != nil {
		return nil, err
	}
	dirs := os.Getenv("XDG_CONFIG_DIRS")
	if dirs == "" {
		dirs = "/etc/xdg"
	}
	return append([]string{user}, filepath.SplitList(dirs)...), nil
}
