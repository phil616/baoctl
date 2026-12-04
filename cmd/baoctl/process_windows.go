package main

import "golang.org/x/sys/windows"

// Suppress Windows Error Reporting's crash dialog. Machine-wide LocalDumps
// and administrator-configured debuggers are controlled by deployment policy.
func protectProcess() {
	mode, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetErrorMode").Call()
	windows.SetErrorMode(uint32(mode) | windows.SEM_NOGPFAULTERRORBOX)
}
