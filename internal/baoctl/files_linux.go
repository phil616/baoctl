package baoctl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Validate every ancestor before accessing a secret. Sticky /tmp is allowed for
// isolated tests; the actual private directory must be owned and mode 0700.
func secureDir(path string, create bool) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return errors.New("目录必须为规范绝对路径，且不能是根目录")
	}
	current := "/"
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) && create {
			if err = os.Mkdir(current, 0700); err != nil {
				return fmt.Errorf("创建受保护目录失败: %w", err)
			}
			info, err = os.Lstat(current)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("路径包含符号链接或非目录对象")
		}
		st := info.Sys().(*syscall.Stat_t)
		if st.Uid != 0 && st.Uid != uint32(os.Geteuid()) {
			return errors.New("目录不属于当前用户或 root")
		}
		if info.Mode().Perm()&0022 != 0 && !(info.Mode()&os.ModeSticky != 0 && i < len(parts)-1 && st.Uid == 0) {
			return errors.New("目录允许其他用户写入")
		}
		if i == len(parts)-1 && (info.Mode().Perm() != 0700 || st.Uid != uint32(os.Geteuid())) {
			return errors.New("私有目录必须由当前用户所有且权限为 0700，请先核对目录用途")
		}
	}
	return nil
}

func checkFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		return errors.New("文件必须为当前用户所有的普通文件、权限 0600，且不能是链接")
	}
	return nil
}

// A stable lock inode serializes all CLI commands on this machine.
func lockState(dir string) (*os.File, error) {
	if err := secureDir(dir, true); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, ".lock")
	if err := checkFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("已有 baoctl 操作正在运行，请等待完成后重试")
	}
	return f, nil
}
func publishFile(temp, path, dir string) error {
	var err error
	if err = os.Rename(temp, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func createPrivateTemp(dir string) (*os.File, error) { return os.CreateTemp(dir, ".baoctl-*") }
func validateOutput(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return errors.New("输出目录必须为规范绝对路径")
	}
	for _, prefix := range []string{"/etc/openbao", "/etc/openbao-agent", "/run/openbao-agent"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return errors.New("不能复用现有 OpenBao/Agent 目录")
		}
	}
	return nil
}
func platformFilename(string) bool         { return true }
func defaultDirs() (string, string, error) { return "/etc/baoctl", "/run/baoctl", nil }
func requireAdmin() error {
	if os.Geteuid() != 0 {
		return errors.New("此命令需要 root，请使用 sudo baoctl")
	}
	return nil
}
