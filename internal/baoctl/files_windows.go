package baoctl

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func requireAdmin() error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("请从提升权限的管理员终端运行 baoctl")
	}
	return nil
}

func defaultDirs() (string, string, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(base, "baoctl", "state"), filepath.Join(base, "baoctl", "output"), nil
}

func platformFilename(s string) bool {
	return filepath.IsLocal(s) && !strings.ContainsAny(s, `<>:"/\|?*~`) && !strings.HasSuffix(s, ".") && !strings.HasSuffix(s, " ") && !strings.HasPrefix(strings.ToLower(s), ".baoctl-")
}

func localPath(path string) error {
	vol := filepath.VolumeName(path)
	if len(vol) != 2 || vol[1] != ':' || !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) <= 3 {
		return errors.New("目录必须是本地卷上的规范绝对路径")
	}
	for _, part := range strings.Split(path[3:], `\`) {
		if !platformFilename(part) {
			return errors.New("目录包含保留或不支持的路径名")
		}
	}
	return nil
}

func validateOutput(path string) error {
	if err := localPath(path); err != nil {
		return err
	}
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return err
	}
	for _, name := range []string{"OpenBao", "OpenBao-Agent"} {
		protected := strings.ToLower(filepath.Join(base, name))
		p := strings.ToLower(path)
		if p == protected || strings.HasPrefix(p, protected+`\`) {
			return errors.New("不能复用 OpenBao/Agent 目录")
		}
	}
	return nil
}

func privateAttributes() (*windows.SecurityAttributes, error) {
	sd, err := windows.SecurityDescriptorFromString("O:BAD:P(A;OICI;FA;;;BA)(A;OICI;FA;;;SY)")
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

func trustedSID(sid *windows.SID) bool {
	return sid != nil && (sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) ||
		// NT SERVICE\TrustedInstaller owns some system ancestors.
		sid.String() == "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464")
}

// Refuse these grants to any identity outside the trusted system principals.
const (
	privateRights windows.ACCESS_MASK = ^windows.ACCESS_MASK(0)
	// The drive root and system ProgramData folder normally permit creating
	// children. Every child is independently checked before use.
	systemAncestorRights windows.ACCESS_MASK = windows.WRITE_OWNER | windows.WRITE_DAC | windows.DELETE | 0x40 /* FILE_DELETE_CHILD */ | windows.GENERIC_ALL
	ancestorRights                           = systemAncestorRights | windows.FILE_WRITE_ATTRIBUTES | windows.FILE_WRITE_EA | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.GENERIC_WRITE
)

func inspectObject(h windows.Handle, directory bool, forbidden windows.ACCESS_MASK) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	attrs := info.FileAttributes
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != directory || (!directory && info.NumberOfLinks != 1) {
		return errors.New("不接受链接或类型异常的文件系统对象")
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || !trustedSID(owner) {
		return errors.New("路径所有者不受信任")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return errors.New("缺少受限 DACL")
	}
	for i := uint16(0); i < acl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(i), &ace); err != nil {
			return err
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("不支持的访问控制项")
		}
		if !trustedSID((*windows.SID)(unsafe.Pointer(&ace.SidStart))) && ace.Mask&forbidden != 0 {
			return fmt.Errorf("路径允许非授权身份访问或修改 (SID %s, mask %#x)", (*windows.SID)(unsafe.Pointer(&ace.SidStart)), ace.Mask)
		}
	}
	return nil
}

func inspectPath(path string, directory bool, forbidden windows.ACCESS_MASK) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return &os.PathError{Op: "检查", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)
	return inspectObject(h, directory, forbidden)
}

func secureDir(path string, create bool) error {
	if err := localPath(path); err != nil {
		return err
	}
	current := path[:3]
	root, _ := windows.UTF16PtrFromString(current)
	var fs [32]uint16
	if windows.GetDriveType(root) != windows.DRIVE_FIXED {
		return errors.New("仅支持本地固定 NTFS 卷")
	}
	if err := windows.GetVolumeInformation(root, nil, 0, nil, nil, nil, &fs[0], uint32(len(fs))); err != nil {
		return err
	}
	if !strings.EqualFold(windows.UTF16ToString(fs[:]), "NTFS") {
		return errors.New("仅支持 NTFS")
	}
	if err := inspectPath(current, true, systemAncestorRights); err != nil {
		return err
	}
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return err
	}
	for _, part := range strings.Split(path[3:], `\`) {
		current = filepath.Join(current, part)
		forbidden := ancestorRights
		if strings.EqualFold(current, programData) {
			forbidden = systemAncestorRights
		}
		if current == path {
			forbidden = privateRights
		}
		err := inspectPath(current, true, forbidden)
		if errors.Is(err, os.ErrNotExist) && create {
			sa, e := privateAttributes()
			if e != nil {
				return e
			}
			p, _ := windows.UTF16PtrFromString(current)
			if e = windows.CreateDirectory(p, sa); e != nil && e != windows.ERROR_ALREADY_EXISTS {
				return e
			}
			err = inspectPath(current, true, forbidden)
		}
		if err != nil {
			return fmt.Errorf("检查目录 %s: %w", current, err)
		}
	}
	return nil
}

func checkFile(path string) error { return inspectPath(path, false, privateRights) }

func privateFile(path string, disposition uint32) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sa, err := privateAttributes()
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, sa, disposition, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	if err := inspectObject(h, false, privateRights); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func createPrivateTemp(dir string) (*os.File, error) {
	return privateFile(filepath.Join(dir, ".baoctl-"+rand.Text()), windows.CREATE_NEW)
}

func publishFile(temp, path, dir string) error {
	from, err := windows.UTF16PtrFromString(temp)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func lockState(dir string) (*os.File, error) {
	if err := secureDir(dir, true); err != nil {
		return nil, err
	}
	f, err := privateFile(filepath.Join(dir, ".lock"), windows.OPEN_ALWAYS)
	if err != nil {
		return nil, err
	}
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		f.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, errors.New("已有 baoctl 操作正在运行")
		}
		return nil, err
	}
	return f, nil
}
