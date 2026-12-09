//go:build !linux

package codemode

import (
	"errors"
	"os/exec"
)

var errUnsupportedPlatform = errors.New("code mode requires Linux memory-limit support")

func ValidatePlatform() error {
	return errUnsupportedPlatform
}

func configureWorkerProcess(*exec.Cmd) {}

func startWorkerProcess(cmd *exec.Cmd) (release func(), err error) {
	return func() {}, cmd.Start()
}

func applyWorkerLimits(int64) error {
	return errUnsupportedPlatform
}
