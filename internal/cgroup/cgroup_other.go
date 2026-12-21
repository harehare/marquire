//go:build !linux

package cgroup

import (
	"errors"
	"log/slog"
	"os/exec"
)

// Manager is not available off Linux.
type Manager struct{}

// Group is never made off Linux; its methods accept nil.
type Group struct{}

func open(Limits, *slog.Logger) (*Manager, error) {
	return nil, errors.New("cgroups are only on Linux")
}

// Attach does nothing off Linux, where there is no Manager.
func (m *Manager) Attach(*exec.Cmd, string, Limits) (*Group, error) { return nil, nil }

func (g *Group) Update(Limits) error  { return nil }
func (g *Group) Limits() Limits       { return Limits{} }
func (g *Group) Release()             {}
func (g *Group) Stats() (Stats, bool) { return Stats{}, false }
