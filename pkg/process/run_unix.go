//go:build !windows

package process

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func SetupProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// Detach child processes into a new session without a controlling terminal (/dev/tty)
	// while making the child the leader of its own process group (pgid == pid).
	// Interactive password/TTY readers (rpassword, getpass, sudo, ssh, gpg) fail fast
	// with ENXIO instead of blocking on /dev/tty or freezing on SIGTTIN/SIGTTOU.
	cmd.SysProcAttr.Setsid = true
	cmd.SysProcAttr.Setpgid = false
	cmd.SysProcAttr.Pgid = 0
	// Only override Cancel when created with exec.CommandContext; os/exec
	// rejects a non-nil Cancel on plain exec.Command instances.
	if cmd.Cancel != nil {
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return os.ErrProcessDone
			}
			err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if err == syscall.ESRCH {
				return os.ErrProcessDone
			}
			return err
		}
	}
}

func KillProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	groupErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if groupErr == syscall.ESRCH {
		groupErr = nil
	}
	processErr := cmd.Process.Kill()
	if errors.Is(processErr, os.ErrProcessDone) {
		processErr = nil
	}
	return errors.Join(groupErr, processErr)
}

func KillPgid(pgid int) error {
	if pgid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}
