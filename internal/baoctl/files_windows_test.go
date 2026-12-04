package baoctl

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func testBase() (string, error) {
	data, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return "", err
	}
	base := filepath.Join(data, "baoctl-test-"+rand.Text())
	return base, secureDir(base, true)
}
func exposeForTest(path string, _ os.FileMode) error {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;BA)(A;;FA;;;SY)(A;;GR;;;BU)")
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}
func TestWindowsNames(t *testing.T) {
	for _, name := range []string{"CON", "com1.env", "log:stream", "hello.", "key ", ".BAOCTL-temp", "KEY~1"} {
		if platformFilename(name) {
			t.Errorf("accepted %q", name)
		}
	}
}
func TestSharingViolationKeepsOutput(t *testing.T) {
	dir, _ := testState(t)
	path := filepath.Join(dir, "output.env")
	if err := atomicWrite(path, []byte("old")); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := atomicWrite(path, []byte("new")); err == nil {
		t.Fatal("expected sharing violation")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "old" {
		t.Fatal("old output lost", err)
	}
}
