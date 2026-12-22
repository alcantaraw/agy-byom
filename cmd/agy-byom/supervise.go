package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"agy-byom/internal/filelock"
)

type supervisorConfig struct {
	exePath        string
	childArgs      []string
	lockPath       string
	initialBackoff time.Duration
	maxBackoff     time.Duration
	healthyReset   time.Duration
	runChild       func(context.Context, string, []string) error
	sleep          func(context.Context, time.Duration) error
	now            func() time.Time
}

func buildChildServeArgs(port int, configPath string) []string {
	args := []string{"serve"}
	if port > 0 {
		args = append(args, "--port", fmt.Sprintf("%d", port))
	}
	if configPath != "" {
		args = append(args, "--config", configPath)
	}
	return args
}

func supervisorLockPath(dataDir string) string {
	return filepath.Join(dataDir, "serve-supervisor.lock")
}

func runSupervisedChild(ctx context.Context, exePath string, childArgs []string) error {
	cmd := exec.CommandContext(ctx, exePath, childArgs...)
	configureSupervisorChild(cmd)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	return cmd.Run()
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func runServeSupervisor(ctx context.Context, cfg supervisorConfig) error {
	if cfg.exePath == "" {
		return errors.New("supervisor: empty executable path")
	}
	if cfg.lockPath == "" {
		return errors.New("supervisor: empty lock path")
	}
	if cfg.initialBackoff <= 0 {
		cfg.initialBackoff = 500 * time.Millisecond
	}
	if cfg.maxBackoff <= 0 {
		cfg.maxBackoff = 5 * time.Second
	}
	if cfg.maxBackoff < cfg.initialBackoff {
		cfg.maxBackoff = cfg.initialBackoff
	}
	if cfg.healthyReset <= 0 {
		cfg.healthyReset = 30 * time.Second
	}
	if cfg.runChild == nil {
		cfg.runChild = runSupervisedChild
	}
	if cfg.sleep == nil {
		cfg.sleep = sleepWithContext
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}

	release, err := filelock.Acquire(ctx, cfg.lockPath, 200*time.Millisecond)
	if err != nil {
		if errors.Is(err, filelock.ErrTimeout) {
			fmt.Fprintln(os.Stderr, "agy-byom serve supervisor already running; exiting")
			return nil
		}
		return fmt.Errorf("acquire supervisor lock: %w", err)
	}
	defer release()

	backoff := cfg.initialBackoff
	for {
		if ctx.Err() != nil {
			return nil
		}
		started := cfg.now()
		err := cfg.runChild(ctx, cfg.exePath, cfg.childArgs)
		if ctx.Err() != nil || err == nil {
			return nil
		}
		if cfg.now().Sub(started) >= cfg.healthyReset {
			backoff = cfg.initialBackoff
		}
		fmt.Fprintf(os.Stderr, "agy-byom serve exited unexpectedly (%v); restarting in %s\n", err, backoff)
		if sleepErr := cfg.sleep(ctx, backoff); sleepErr != nil {
			return nil
		}
		backoff *= 2
		if backoff > cfg.maxBackoff {
			backoff = cfg.maxBackoff
		}
	}
}
