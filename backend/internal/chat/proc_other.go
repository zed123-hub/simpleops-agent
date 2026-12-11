//go:build !unix

package chat

// processAlive 在非 Unix 系统上无法简单判断，一律当作还在，只靠心跳超时判断回答中断。
func processAlive(int) bool { return true }
