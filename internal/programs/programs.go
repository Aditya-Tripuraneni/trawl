// Package programs finds the other programs that belong to this one.
package programs

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// Find looks for a program next to the running one, which is where the build and
// packages put it, and then in PATH.
func Find(name string) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return FindNextTo(executable, name)
}

// FindNextTo looks for a program next to another one, and then in PATH.
func FindNextTo(executable, name string) (string, error) {
	// The program may have been started through a link in a bin directory.
	if target, err := filepath.EvalSymlinks(executable); err == nil {
		executable = target
	}
	sibling := filepath.Join(filepath.Dir(executable), name)
	if program, err := exec.LookPath(sibling); err == nil {
		return program, nil
	}
	program, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s is neither at %s nor in PATH", name, sibling)
	}
	return program, nil
}
