//go:build scenario && !windows && !linux

package web

import (
	"errors"
	"time"
)

func processCPU(int) (time.Duration, error) {
	return 0, errors.New("host CPU is read on Windows and Linux only")
}

func runnerCPU() (model, governor string) { return "unknown", "none" }
