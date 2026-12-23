//go:build !linux

package platform

import (
	"errors"
	"os/exec"
)

// Budget is a memory limit programs share, which nib sets on Linux only.
type Budget struct{}

// Budgets says why this system gives nib no budgets.
func Budgets() error { return errors.New("nib limits a program's memory on Linux only") }

// NewBudget fails as Budgets says.
func NewBudget(int64) (*Budget, error) { return nil, Budgets() }

// Place leaves cmd as it is.
func (*Budget) Place(*exec.Cmd) {}

// Toll counts nothing.
func (*Budget) Toll() (over, ended int) { return 0, 0 }

// Close has nothing to let go of.
func (*Budget) Close() {}

// FirstToGo leaves the choice of what goes first to the system.
func FirstToGo(int) {}

// FirstToGo marks nothing.
func (*Budget) FirstToGo() {}
