package baoctl

import "os"

func testBase() (string, error)                         { return os.MkdirTemp("", "baoctl-test-") }
func exposeForTest(path string, mode os.FileMode) error { return os.Chmod(path, mode) }
