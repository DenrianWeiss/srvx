package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"srvx"
)

func main() {
	var cfg srvx.Config
	multiple, err := configure(flag.CommandLine, os.Args[1:], &cfg)
	badSettings := err != nil
	if !badSettings {
		err = run(cfg, multiple)
	}
	if err != nil {
		log.Print(err)
		if runtime.GOOS == "windows" {
			os.Exit(startupCode(err, badSettings))
		}
		os.Exit(1)
	}
}

// Windows GUI launches without a console. Report a category without
// passing configuration contents or filesystem paths to the UI.
func startupCode(err error, badSettings bool) int {
	var op *net.OpError
	switch {
	case errors.Is(err, errAlreadyRunning):
		return 20
	case errors.Is(err, os.ErrPermission), errors.Is(err, srvx.ErrPrivateState):
		return 21
	case badSettings:
		return 22
	case errors.As(err, &op):
		return 23
	default:
		return 1
	}
}

func configure(fs *flag.FlagSet, args []string, cfg *srvx.Config) (bool, error) {
	fs.BoolVar(&cfg.PreferPairPort, "prefer-pair-port", false, "prefer the desktop pairing port when listen is unspecified")
	multiple := fs.Bool("allow-multiple", false, "allow an additional instance with separate state and IPC endpoint")
	fs.BoolVar(&cfg.DisableQUIC, "no-quic", false, "use TCP + TLS only")
	configFile := fs.String("config", "", configHelp)
	fs.StringVar(&cfg.DataDir, "data-dir", "", dataHelp)
	fs.StringVar(&cfg.Endpoint, "endpoint", "", "local IPC endpoint (Unix socket or Windows named pipe)")
	fs.StringVar(&cfg.Listen, "listen", "0.0.0.0:0", "TCP and QUIC listen address")
	fs.StringVar(&cfg.Advertise, "advertise", "", "reachable host:port announced to other devices")
	fs.StringVar(&cfg.Name, "name", "", "device name (default: hostname)")
	fs.BoolVar(&cfg.DisableDiscovery, "no-discovery", false, "disable local discovery")
	if err := fs.Parse(args); err != nil {
		return false, err
	}
	if fs.NArg() != 0 {
		return false, fmt.Errorf("unexpected arguments")
	}
	if err := readSettings(fs, *configFile); err != nil {
		return false, err
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "listen" {
			cfg.PreferPairPort = false
		}
	})
	if err := applyDefaults(cfg); err != nil {
		return false, err
	}
	return *multiple, nil
}

func run(cfg srvx.Config, multiple bool) error {
	dir, err := instanceDir()
	if err != nil {
		return err
	}
	lock, err := acquireInstance(dir, multiple)
	if err != nil {
		return err
	}
	defer lock.Close()
	n, err := srvx.New(cfg)
	if err != nil {
		return err
	}
	defer n.Close()
	if err := n.Start(); err != nil {
		return err
	}
	// Publish only the primary instance. Explicit workspaces never replace it.
	if !multiple {
		path := filepath.Join(dir, "primary.endpoint")
		if err := publishEndpoint(path, n.Endpoint()); err != nil {
			log.Printf("cannot publish local endpoint: %v", err)
		} else {
			defer os.Remove(path)
		}
	}
	fmt.Println(n.Endpoint())
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	<-stop
	return nil
}

// The caller holds the primary instance lock for the lifetime of this file.
func publishEndpoint(path, endpoint string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".primary-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(endpoint)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
