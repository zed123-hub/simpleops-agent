//go:build unix

package chat

import (
	"errors"
	"syscall"
)

// processAlive 判断本机上这个进程还在不在（发 0 号信号，只检查不打扰）。
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
