package main

import (
	"path/filepath"

	"golang.org/x/sys/windows"
	"srvx"
)

const configHelp = "TOML file (default: search %APPDATA% and %ProgramData% for srvx/srvx.toml)"
const dataHelp = "private data directory (default: %LOCALAPPDATA%/srvx)"

func configDirs() ([]string, error) {
	user, err := windows.KnownFolderPath(windows.FOLDERID_RoamingAppData, 0)
	if err != nil {
		return nil, err
	}
	machine, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return nil, err
	}
	return []string{user, machine}, nil
}

func localDir() (string, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "srvx"), nil
}

func instanceDir() (string, error) {
	base, err := localDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "run"), nil
}

func applyDefaults(cfg *srvx.Config) error {
	if cfg.DataDir != "" {
		return nil
	}
	dir, err := localDir()
	if err != nil {
		return err
	}
	cfg.DataDir = dir
	return nil
}
