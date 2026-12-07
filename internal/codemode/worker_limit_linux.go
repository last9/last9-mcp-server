//go:build linux

package codemode

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func ValidatePlatform() error {
	return nil
}

func configureWorkerProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

func applyWorkerMemoryLimit(headroom int64) error {
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return fmt.Errorf("read worker memory usage: %w", err)
	}
	pages, err := strconv.ParseUint(strings.Fields(string(statm))[0], 10, 64)
	if err != nil {
		return fmt.Errorf("parse worker memory usage: %w", err)
	}
	limit := pages*uint64(os.Getpagesize()) + uint64(headroom) + uint64(workerRuntimeReserve)
	return unix.Prlimit(0, unix.RLIMIT_AS, &unix.Rlimit{Cur: limit, Max: limit}, nil)
}
