//go:build linux

package codemode

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// workerMaxOpenFiles caps the worker's descriptors. It needs only its stdio
// pipes and the Go runtime's poller, and scripts have no file API.
const workerMaxOpenFiles = 16

func ValidatePlatform() error {
	if workerAuditArch == 0 {
		return fmt.Errorf("code mode has no worker syscall filter for linux/%s", runtime.GOARCH)
	}
	return nil
}

func configureWorkerProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

// startWorkerProcess forks cmd from a locked thread with no_new_privs, which is
// never unlocked so the runtime ends it instead of reusing it. It lives until
// release, because Pdeathsig fires when the forking thread exits.
func startWorkerProcess(cmd *exec.Cmd) (release func(), err error) {
	started := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		if unix.Gettid() != unix.Getpid() {
			forkFromRestrictedThread(cmd, started, done)
			return
		}
		// The runtime never ends its main thread, so it must not carry
		// no_new_privs. Holding it locked forces the fork onto another thread.
		locked := make(chan struct{})
		go func() {
			runtime.LockOSThread()
			close(locked)
			forkFromRestrictedThread(cmd, started, done)
		}()
		<-locked
		runtime.UnlockOSThread()
	}()
	if err := <-started; err != nil {
		close(done)
		return nil, err
	}
	return func() { close(done) }, nil
}

// forkFromRestrictedThread must run on a locked thread other than the main one.
func forkFromRestrictedThread(cmd *exec.Cmd, started chan<- error, done <-chan struct{}) {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		started <- fmt.Errorf("set worker no_new_privs: %w", err)
		return
	}
	started <- cmd.Start()
	<-done
}

func applyWorkerLimits(headroom int64) error {
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return fmt.Errorf("read worker memory usage: %w", err)
	}
	pages, err := strconv.ParseUint(strings.Fields(string(statm))[0], 10, 64)
	if err != nil {
		return fmt.Errorf("parse worker memory usage: %w", err)
	}
	limit := pages*uint64(os.Getpagesize()) + uint64(headroom) + uint64(workerRuntimeReserve)
	if err := unix.Prlimit(0, unix.RLIMIT_AS, &unix.Rlimit{Cur: limit, Max: limit}, nil); err != nil {
		return fmt.Errorf("limit worker memory: %w", err)
	}
	if err := unix.Prlimit(0, unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: workerMaxOpenFiles, Max: workerMaxOpenFiles}, nil); err != nil {
		return fmt.Errorf("limit worker open files: %w", err)
	}
	return filterWorkerSyscalls()
}
