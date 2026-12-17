//go:build !linux

package cgroup

import (
	"errors"
	"log/slog"
	"os/exec"
)

// Manager is not available off Linux.
type Manager struct{}

func open(Limits, *slog.Logger) (*Manager, error) {
	return nil, errors.New("cgroups are only on Linux")
}

// Attach does nothing off Linux, where there is no Manager.
func (m *Manager) Attach(*exec.Cmd, string) (func(), error) { return func() {}, nil }
