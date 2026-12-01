//go:build !linux

package codemode

import "errors"

func applyWorkerMemoryLimit(int64) error {
	return errors.New("code mode requires a platform with enforceable worker memory limits")
}
