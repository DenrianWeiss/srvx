package main

import (
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"srvx"
)

func TestLoadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "srvx.toml")
	load := func(s string) (string, string, bool, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		name := fs.String("name", "", "")
		addr := fs.String("listen", "", "")
		off := fs.Bool("no-discovery", false, "")
		if err := fs.Parse([]string{"--listen", ":3456"}); err != nil {
			t.Fatal(err)
		}
		err := loadConfig(fs, path)
		return *name, *addr, *off, err
	}
	name, addr, off, err := load("name = \"工作区 #1\" # comment\nlisten=':1234'\nno_discovery=true\ncentralized=false\n")
	if err != nil || name != "工作区 #1" || addr != ":3456" || !off {
		t.Fatal(name, addr, off, err)
	}
	for _, s := range []string{"centralized=true", "other=1", "name='a'\nname='b'", "name=123", "name='x' trailing", "no_discovery=1"} {
		if _, _, _, err := load(s); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
}

func TestQUICSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "srvx.toml")
	if err := os.WriteFile(path, []byte("no_quic = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	disabled := fs.Bool("no-quic", false, "")
	if err := loadConfig(fs, path); err != nil || !*disabled {
		t.Fatalf("no_quic=%v, err %v", *disabled, err)
	}
}

func TestXDGStartup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix XDG paths")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "relative")
	t.Setenv("XDG_DATA_HOME", "relative")
	t.Setenv("XDG_RUNTIME_DIR", "relative")
	t.Setenv("XDG_CONFIG_DIRS", "relative:"+home+"/first:"+home+"/second")
	parse := func(args ...string) (srvx.Config, error) {
		var cfg srvx.Config
		_, err := configure(flag.NewFlagSet("test", flag.ContinueOnError), args, &cfg)
		return cfg, err
	}
	cfg, err := parse()
	if err != nil || cfg.DataDir != home+"/.local/share/srvx" || cfg.Endpoint != "" {
		t.Fatal(cfg, err)
	}
	write := func(dir, content string) string {
		path := home + "/" + dir + "/srvx/srvx.toml"
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	second := write("second", "name='second'")
	write("first", "name='first'")
	if cfg, err := parse(); err != nil || cfg.Name != "first" {
		t.Fatal(cfg, err)
	}
	write(".config", "name='user'")
	if cfg, err := parse(); err != nil || cfg.Name != "user" {
		t.Fatal(cfg, err)
	}
	t.Setenv("XDG_RUNTIME_DIR", home+"/run")
	t.Setenv("XDG_DATA_HOME", home+"/data")
	t.Setenv("XDG_CONFIG_HOME", home+"/cfg")
	write("cfg", "name='custom'")
	if cfg, err := parse(); err != nil || cfg.Name != "custom" || cfg.DataDir != home+"/data/srvx" || cfg.Endpoint != home+"/run/srvx.sock" {
		t.Fatal(cfg, err)
	}
	write("cfg", "name='custom'\ndata_dir='workspace'")
	if cfg, err := parse("--name", "cli"); err != nil || cfg.Name != "cli" || cfg.DataDir != "workspace" || cfg.Endpoint != "" || cfg.LegacyDataDir != "" {
		t.Fatal(cfg, err)
	}
	write("cfg", "invalid")
	if _, err := parse(); err == nil {
		t.Fatal("ignored broken config")
	}
	if cfg, err := parse("--config", second); err != nil || cfg.Name != "second" {
		t.Fatal(cfg, err)
	}
	if _, err := parse("--config", home+"/missing"); err == nil {
		t.Fatal("ignored missing explicit config")
	}
}
