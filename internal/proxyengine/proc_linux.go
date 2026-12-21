//go:build linux

package proxyengine

import (
	"os/exec"
	"syscall"
	"time"
)

// configureSubprocess 在 Linux 下将 sing-box 放入独立进程组并设置 Pdeathsig，
// 主进程异常退出时内核自动发送 SIGTERM，杜绝孤儿与僵尸进程。
func configureSubprocess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGTERM,
	}
}

// signalReload 向运行中的 sing-box 进程发送 SIGHUP 触发热重载。
func signalReload(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return errReloadUnsupported
	}
	return cmd.Process.Signal(syscall.SIGHUP)
}

// terminateSubprocess 向整个进程组先发送 SIGTERM 等待优雅退出，超时后 SIGKILL 兜底。
func terminateSubprocess(cmd *exec.Cmd, waitDone <-chan struct{}, timeout time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case <-waitDone:
		return
	case <-time.After(timeout):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
		}
	}
}
