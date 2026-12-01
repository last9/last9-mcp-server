//go:build !linux

package codemode

import "errors"

var errUnsupportedPlatform = errors.New("code mode requires Linux memory-limit support")

func ValidatePlatform() error {
	return errUnsupportedPlatform
}

func applyWorkerMemoryLimit(int64) error {
	return errUnsupportedPlatform
}
