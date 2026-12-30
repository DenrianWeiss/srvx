package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The standalone build accepts top-level TOML strings and booleans only.
// Do not silently reinterpret unsupported TOML constructs as settings.
func loadConfig(flags *flag.FlagSet, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	overrides := map[string]bool{}
	flags.Visit(func(fl *flag.Flag) { overrides[fl.Name] = true })
	seen := map[string]bool{}
	scan := bufio.NewScanner(f)
	for line := 1; scan.Scan(); line++ {
		text := strings.TrimSpace(scan.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		key, value, found := strings.Cut(text, "=")
		key = strings.TrimSpace(key)
		if !found || seen[key] || !utf8.ValidString(text) {
			return fmt.Errorf("%s:%d: invalid or duplicate setting %q", path, line, key)
		}
		seen[key] = true
		var decoded string
		switch key {
		case "name", "data_dir", "endpoint", "listen", "advertise":
			decoded, err = tomlString(strings.TrimSpace(value))
			if err != nil {
				return fmt.Errorf("%s:%d: %w", path, line, err)
			}
		case "no_discovery", "no_quic", "centralized":
			v, _, _ := strings.Cut(value, "#")
			decoded = strings.TrimSpace(v)
			if decoded != "true" && decoded != "false" {
				return fmt.Errorf("%s:%d: expected boolean", path, line)
			}
			if key == "centralized" {
				if decoded == "true" {
					return fmt.Errorf("%s:%d: centralized mode is reserved and cannot be enabled", path, line)
				}
				continue
			}
		default:
			return fmt.Errorf("%s:%d: unsupported setting %q", path, line, key)
		}
		name := strings.ReplaceAll(key, "_", "-")
		if !overrides[name] {
			if err := flags.Set(name, decoded); err != nil {
				return fmt.Errorf("%s:%d: %w", path, line, err)
			}
		}
	}
	return scan.Err()
}

func tomlString(raw string) (string, error) {
	invalid := errors.New("expected a single-line TOML string")
	if len(raw) < 2 || (raw[0] != '"' && raw[0] != 39) {
		return "", invalid
	}
	for i := 1; i < len(raw); i++ {
		if raw[i] < 32 && raw[i] != '\t' || raw[i] == 127 {
			return "", invalid
		}
		if raw[i] == raw[0] {
			tail := strings.TrimSpace(raw[i+1:])
			if tail != "" && tail[0] != '#' {
				return "", invalid
			}
			if raw[0] == 39 {
				return raw[1:i], nil
			}
			return strconv.Unquote(raw[:i+1])
		}
		if raw[0] == '"' && raw[i] == '\\' {
			i++
			if i >= len(raw) || !strings.ContainsRune(`"\btnfruU`, rune(raw[i])) {
				return "", invalid
			}
		}
	}
	return "", invalid
}

func readSettings(fs *flag.FlagSet, explicit string) error {
	if explicit != "" {
		return loadConfig(fs, explicit)
	}
	dirs, err := configDirs()
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		err := loadConfig(fs, filepath.Join(dir, "srvx", "srvx.toml"))
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
