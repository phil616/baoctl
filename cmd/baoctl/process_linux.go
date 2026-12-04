package main

import (
	"fmt"
	"os"
	"syscall"
)

func protectProcess() { // Credentials and rendered files must never appear in a core dump.
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{}); err != nil {
		fmt.Fprintln(os.Stderr, "无法禁用 core dump")
		os.Exit(1)
	}
	syscall.Umask(0077)
}
