// Package harness starts Trawl clusters and other servers for the benchmark
// programs, and holds what those programs share: the query set, statistics and
// a description of the machine.
package harness

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Process is a server this program started. Only processes started here are
// ever signalled.
type Process struct {
	Name string

	cmd    *exec.Cmd
	log    string
	exited chan struct{} // closed once the process is gone
}

// StartProcess runs a program with its output going to logDir/name.log. env is
// added to this program's environment.
func StartProcess(logDir, name string, env []string, program string, args ...string) (*Process, error) {
	logPath := filepath.Join(logDir, name+".log")
	// Appended to, so that a restart does not erase why the last run ended.
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	defer log.Close() // the child has its own descriptor

	cmd := exec.Command(program, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = log, log
	// Its own process group, so that Ctrl-C reaches only this program, which
	// then stops the servers in order.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	p := &Process{Name: name, cmd: cmd, log: logPath, exited: make(chan struct{})}
	go func() {
		cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

// Exited is closed when the process has ended, for whatever reason.
func (p *Process) Exited() <-chan struct{} { return p.exited }

// Pid returns the process ID.
func (p *Process) Pid() int { return p.cmd.Process.Pid }

// Signal sends a signal, such as SIGHUP to make a shard load its index again.
func (p *Process) Signal(sig os.Signal) error { return p.cmd.Process.Signal(sig) }

// Kill ends the process with SIGKILL, as a crash or a lost machine would, and
// waits until it is gone.
func (p *Process) Kill() {
	p.cmd.Process.Kill()
	<-p.exited
}

// Stop asks the process to finish with SIGTERM and kills it if it has not
// within the grace period.
func (p *Process) Stop(grace time.Duration) error {
	p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.exited:
		return nil
	case <-time.After(grace):
		p.Kill()
		return fmt.Errorf("%s did not stop within %v and was killed", p.Name, grace)
	}
}

// failure describes a process that ended or misbehaved, with the end of its
// log, which usually says why.
func (p *Process) failure(what string) error {
	content, _ := os.ReadFile(p.log)
	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	tail := strings.Join(lines[max(0, len(lines)-8):], "\n  ")
	return fmt.Errorf("%s %s; end of %s:\n  %s", p.Name, what, p.log, tail)
}

// waitReady polls check until it succeeds, the process ends, or time is up.
func (p *Process) waitReady(ctx context.Context, timeout time.Duration, check func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		err := check(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-p.exited:
			return p.failure("ended before it was ready")
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err()
			}
			return p.failure(fmt.Sprintf("was not ready after %v (%v)", timeout, err))
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// freeAddresses returns n loopback addresses on which nothing is listening. The
// ports are held until all are chosen, so they differ from each other. Another
// program could still take one before it is used; the server then fails to
// start, and says so.
func freeAddresses(n int) ([]string, error) {
	addrs := make([]string, n)
	for i := range addrs {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		defer l.Close()
		addrs[i] = l.Addr().String()
	}
	return addrs, nil
}

// StartHTTPServer starts a program that serves HTTP and waits until readyPath
// answers. args is given the address to listen on.
func StartHTTPServer(ctx context.Context, logDir, name string, env []string, readyPath, program string,
	args func(addr string) []string,
) (p *Process, url string, err error) {
	addrs, err := freeAddresses(1)
	if err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, "", err
	}
	p, err = StartProcess(logDir, name, env, program, args(addrs[0])...)
	if err != nil {
		return nil, "", err
	}
	url = "http://" + addrs[0]
	err = p.waitReady(ctx, startTimeout, func(ctx context.Context) error { return getOK(ctx, url+readyPath) })
	if err != nil {
		return nil, "", errors.Join(err, p.Stop(stopTimeout))
	}
	return p, url, nil
}
