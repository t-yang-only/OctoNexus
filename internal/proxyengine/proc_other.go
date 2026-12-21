//go:build !linux

package proxyengine

import (
	"os/exec"
	"time"
)

// configureSubprocess 在非 Linux 平台（如 Windows/macOS 开发环境）保持空操作。
func configureSubprocess(_ *exec.Cmd) {}

// signalReload 在非 Linux 平台返回不支持热重载，调用方自动降级为平滑重启。
func signalReload(_ *exec.Cmd) error {
	return errReloadUnsupported
}

// terminateSubprocess 终止子进程并等待退出，避免进程残留。
func terminateSubprocess(cmd *exec.Cmd, waitDone <-chan struct{}, timeout time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	select {
	case <-waitDone:
	case <-time.After(timeout):
	}
}
