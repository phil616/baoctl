package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"baoctl/internal/baoctl"
)

func main() {
	protectProcess()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := baoctl.Run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "失败:", err)
		os.Exit(1)
	}
}
