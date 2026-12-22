package main

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildChildServeArgs(t *testing.T) {
	tests := []struct {
		name       string
		port       int
		configPath string
		want       []string
	}{
		{"defaults", 0, "", []string{"serve"}},
		{"port only", 24181, "", []string{"serve", "--port", "24181"}},
		{"config only", 0, "/tmp/cfg.json", []string{"serve", "--config", "/tmp/cfg.json"}},
		{"port and config", 24181, "/tmp/cfg.json", []string{"serve", "--port", "24181", "--config", "/tmp/cfg.json"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := buildChildServeArgs(tc.port, tc.configPath)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("buildChildServeArgs(%d, %q) = %v, want %v", tc.port, tc.configPath, got, tc.want)
			}
			for _, a := range got {
				if a == "--supervise" {
					t.Fatalf("child args must not contain --supervise: %v", got)
				}
			}
		})
	}
}

func TestSupervisorRestartsOnCrashAndResetsBackoff(t *testing.T) {
	lockPath := supervisorLockPath(t.TempDir())
	var (
		mu          sync.Mutex
		fakeNow     = time.Unix(1_700_000_000, 0)
		sleeps      []time.Duration
		runCalls    int
		advanceNext = []time.Duration{100 * time.Millisecond, 100 * time.Millisecond, 35 * time.Second}
	)
	cfg := supervisorConfig{
		exePath:        "/bin/true",
		childArgs:      []string{"serve"},
		lockPath:       lockPath,
		initialBackoff: 500 * time.Millisecond,
		maxBackoff:     5 * time.Second,
		healthyReset:   30 * time.Second,
		now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return fakeNow
		},
		runChild: func(ctx context.Context, exe string, args []string) error {
			mu.Lock()
			idx := runCalls
			runCalls++
			if idx < len(advanceNext) {
				fakeNow = fakeNow.Add(advanceNext[idx])
			}
			mu.Unlock()
			if idx < 3 {
				return errors.New("simulated crash")
			}
			return nil
		},
		sleep: func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			sleeps = append(sleeps, d)
			mu.Unlock()
			return nil
		},
	}

	if err := runServeSupervisor(context.Background(), cfg); err != nil {
		t.Fatalf("runServeSupervisor: %v", err)
	}
	wantSleeps := []time.Duration{500 * time.Millisecond, time.Second, 500 * time.Millisecond}
	if !reflect.DeepEqual(sleeps, wantSleeps) {
		t.Fatalf("sleeps = %v, want %v", sleeps, wantSleeps)
	}
}

func TestSupervisorStopsOnContextCancel(t *testing.T) {
	lockPath := supervisorLockPath(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	var sleepCalls int32
	var runCalls int32
	cfg := supervisorConfig{
		exePath:        "/bin/true",
		childArgs:      []string{"serve"},
		lockPath:       lockPath,
		initialBackoff: 100 * time.Millisecond,
		maxBackoff:     time.Second,
		runChild: func(context.Context, string, []string) error {
			atomic.AddInt32(&runCalls, 1)
			cancel()
			return errors.New("crash while stopping")
		},
		sleep: func(ctx context.Context, d time.Duration) error {
			atomic.AddInt32(&sleepCalls, 1)
			return ctx.Err()
		},
	}
	if err := runServeSupervisor(ctx, cfg); err != nil {
		t.Fatalf("runServeSupervisor on cancel = %v, want nil", err)
	}
	if got := atomic.LoadInt32(&runCalls); got != 1 {
		t.Fatalf("runChild calls = %d, want 1", got)
	}
	if got := atomic.LoadInt32(&sleepCalls); got != 0 {
		t.Fatalf("sleep calls = %d, want 0 after cancel", got)
	}
}

func TestSupervisorSingleInstanceLock(t *testing.T) {
	lockPath := supervisorLockPath(t.TempDir())
	started := make(chan struct{})
	releaseChild := make(chan struct{})
	firstDone := make(chan error, 1)

	go func() {
		firstDone <- runServeSupervisor(context.Background(), supervisorConfig{
			exePath:   "/bin/true",
			childArgs: []string{"serve"},
			lockPath:  lockPath,
			runChild: func(context.Context, string, []string) error {
				close(started)
				<-releaseChild
				return nil
			},
		})
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first supervisor did not start child in time")
	}

	var secondChildCalled int32
	err := runServeSupervisor(context.Background(), supervisorConfig{
		exePath:   "/bin/true",
		childArgs: []string{"serve"},
		lockPath:  lockPath,
		runChild: func(context.Context, string, []string) error {
			atomic.AddInt32(&secondChildCalled, 1)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("second supervisor returned error %v, want nil", err)
	}
	if got := atomic.LoadInt32(&secondChildCalled); got != 0 {
		t.Fatalf("second supervisor ran child %d times, want 0", got)
	}

	close(releaseChild)
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first supervisor returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first supervisor did not exit in time")
	}
}
