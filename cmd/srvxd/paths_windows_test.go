package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"srvx"
)

func TestWindowsPaths(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dirs, err := configDirs()
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 2 || !strings.EqualFold(dirs[0], os.Getenv("APPDATA")) || !strings.EqualFold(dirs[1], os.Getenv("ProgramData")) {
		t.Fatal(dirs)
	}
	var cfg srvx.Config
	if err := applyDefaults(&cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(cfg.DataDir, filepath.Join(os.Getenv("LOCALAPPDATA"), "srvx")) || cfg.LegacyDataDir != "" {
		t.Fatal(cfg)
	}
	run, err := instanceDir()
	if err != nil || run != filepath.Join(cfg.DataDir, "run") {
		t.Fatal(run, err)
	}
}

func TestWindowsWorkspace(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "srvx.toml")
	if err := os.WriteFile(config, []byte("name='win-test'"), 0600); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(dir, "workspace")
	var cfg srvx.Config
	_, err := configure(flag.NewFlagSet("test", flag.ContinueOnError), []string{"--config", config, "--data-dir", data, "--no-discovery", "--listen", "127.0.0.1:0"}, &cfg)
	if err != nil || cfg.Name != "win-test" || cfg.DataDir != data {
		t.Fatal(cfg, err)
	}
	n, err := srvx.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "state.db")); err != nil {
		t.Fatal(err)
	}
	timeout := 2 * time.Second
	conn, err := winio.DialPipe(n.Endpoint(), &timeout)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}
