package sshexec

import (
	"context"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 同一台主机的执行名额用完时，后来的命令要排队；不同主机互不影响。
func TestAcquireLimitsCommandsPerHost(t *testing.T) {
	e := NewExecutor(time.Second, 1024, 1)
	vm1 := &inventory.Host{Address: "10.0.0.1"}
	vm2 := &inventory.Host{Address: "10.0.0.2"}

	release, err := e.acquire(context.Background(), vm1)
	if err != nil {
		t.Fatal(err)
	}

	// vm1 的名额被占着：等不到，超时返回错误。
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := e.acquire(ctx, vm1); err == nil {
		t.Fatal("名额用完时应排队等待，直到超时")
	}

	// vm2 不受影响。
	release2, err := e.acquire(context.Background(), vm2)
	if err != nil {
		t.Fatalf("另一台主机不应被阻塞: %v", err)
	}
	release2()

	// vm1 释放后可以再次获得名额。
	release()
	release3, err := e.acquire(context.Background(), vm1)
	if err != nil {
		t.Fatalf("释放后应能再次执行: %v", err)
	}
	release3()
}
