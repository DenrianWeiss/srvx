package main

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestUserInstanceLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "user")
	take := func(multiple bool) *os.File {
		t.Helper()
		f, err := acquireInstance(dir, multiple)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	duplicate := func() {
		t.Helper()
		f, err := acquireInstance(dir, false)
		if f != nil {
			f.Close()
		}
		if !errors.Is(err, errAlreadyRunning) {
			t.Fatalf("expected duplicate error, got %v", err)
		}
	}
	first := take(false)
	duplicate()
	second := take(true)
	first.Close()
	duplicate()
	second.Close()
	take(false).Close()
	other := take(true)
	duplicate()
	other.Close()
}

func TestConcurrentUserStartup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "user")
	winners := make(chan *os.File, 16)
	var wg sync.WaitGroup
	for range cap(winners) {
		wg.Go(func() {
			f, err := acquireInstance(dir, false)
			if err == nil {
				winners <- f
			} else if !errors.Is(err, errAlreadyRunning) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	close(winners)
	if len(winners) != 1 {
		t.Errorf("expected one winner, got %d", len(winners))
	}
	for f := range winners {
		f.Close()
	}
}
