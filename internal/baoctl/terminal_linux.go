package baoctl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

type terminal struct {
	f      *os.File
	reader *bufio.Reader
	ctx    context.Context
}

func openTerminal(ctx context.Context) (*terminal, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil || !term.IsTerminal(int(f.Fd())) {
		if f != nil {
			f.Close()
		}
		return nil, errors.New("交互输入需要终端；通过 SSH 操作时请使用 -t")
	}
	return &terminal{f, bufio.NewReader(f), ctx}, nil
}
func (t *terminal) password(ctx context.Context, label string) (password string, err error) {
	fd := int(t.f.Fd())
	state, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return "", errors.New("无法读取终端状态")
	}
	// Disable echo before displaying the prompt: a fast terminal client can
	// respond immediately. Keep canonical input and signal handling enabled.
	hidden := *state
	hidden.Lflag &^= unix.ECHO | unix.ECHONL
	hidden.Lflag |= unix.ICANON | unix.ISIG
	hidden.Iflag |= unix.ICRNL
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &hidden); err != nil {
		return "", errors.New("无法关闭终端回显")
	}
	defer func() {
		if restoreErr := unix.IoctlSetTermios(fd, unix.TCSETS, state); restoreErr != nil {
			password = ""
			err = errors.Join(err, errors.New("无法恢复终端状态"))
		}
	}()
	if _, err := fmt.Fprintf(t.f, "%s（不回显）: ", label); err != nil {
		return "", errors.New("无法显示密码提示")
	}
	// Poll in this goroutine so cancellation restores the terminal without a
	// background ReadPassword later overwriting its restored state.
	var secret []byte
	defer func() { clear(secret) }()
	var char [1]byte
	defer clear(char[:])
	for {
		if ctx.Err() != nil {
			return "", errors.New("密码输入已取消")
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, pollErr := unix.Poll(fds, 100)
		if errors.Is(pollErr, unix.EINTR) {
			continue
		}
		if pollErr != nil || fds[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return "", errors.New("密码读取失败")
		}
		if n == 0 {
			continue
		}
		n, readErr := unix.Read(fd, char[:])
		if errors.Is(readErr, unix.EINTR) {
			continue
		}
		if readErr != nil || n == 0 {
			return "", errors.New("密码读取失败")
		}
		if char[0] == '\n' {
			fmt.Fprintln(t.f)
			if len(secret) == 0 {
				return "", errors.New("密码不能为空")
			}
			return string(secret), nil
		}
		secret = append(secret, char[0])
	}
}

func (t *terminal) close() { t.f.Close() }
