package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"srvx"
)

// Use temporary databases even for the default-pipe check. An existing
// default daemon must be stopped before running this integration test.
func TestWindowsClient(t *testing.T) {
	ctl := os.Getenv("SRVX_TEST_CTL")
	if ctl == "" {
		t.Skip("set SRVX_TEST_CTL to the absolute path of srvxctl.exe")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	start := func(name, endpoint string) *srvx.Node {
		t.Helper()
		n, err := srvx.New(srvx.Config{DataDir: filepath.Join(t.TempDir(), name), Name: name, Endpoint: endpoint, Listen: "127.0.0.1:0", DisableDiscovery: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.Close() })
		if err = n.Start(); err != nil {
			t.Fatal(err)
		}
		return n
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := localDir()
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(strings.ToLower(dir)))
	a := start("甲", fmt.Sprintf(`\\.\pipe\srvx-%s-%x`, user.User.Sid.String(), hash[:12]))
	b := start("乙", "")
	t.Setenv("SRVX_ENDPOINT", "")
	t.Setenv("SRVX_TRACE", "")
	run := func(args ...string) string {
		t.Helper()
		data, err := exec.CommandContext(ctx, ctl, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", args[0], err, data)
		}
		return strings.TrimSuffix(string(data), "\n")
	}
	id := strings.Split(run("--endpoint", b.Endpoint(), "init"), "\t")
	if len(id) != 2 {
		t.Fatal(id)
	}
	run("--endpoint", a.Endpoint(), "join", run("--endpoint", b.Endpoint(), "invite"))
	devices := run("devices")
	if !strings.Contains(devices, "\t甲\t") || !strings.Contains(devices, id[1]) {
		t.Fatal(devices)
	}
	t.Setenv("SRVX_ENDPOINT", b.Endpoint())
	if !strings.Contains(run("devices"), "\t乙\t") {
		t.Fatal("environment endpoint not selected")
	}
	echo := exec.CommandContext(ctx, ctl, "echo", "echo", "测试", "1")
	if err := echo.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { echo.Process.Kill(); echo.Wait() }()
	deadline := time.Now().Add(10 * time.Second)
	for run("--endpoint", a.Endpoint(), "services", id[1]) != "echo\t1" {
		if time.Now().After(deadline) {
			t.Fatal("echo registration timed out")
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, mode := range []string{"stream", "datagram"} {
		payload := strings.Repeat("测", 1024)
		got := run("--endpoint", a.Endpoint(), "send", id[1], "echo", "1", mode, "", payload)
		if got != "\n"+payload {
			t.Fatalf("%s: unexpected response length %d", mode, len(got))
		}
	}
}
