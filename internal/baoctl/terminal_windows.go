package baoctl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

type terminal struct {
	f, input *os.File
	reader   *bufio.Reader
	ctx      context.Context
}

func openTerminal(ctx context.Context) (*terminal, error) {
	input, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		return nil, errors.New("交互输入需要 Windows 控制台")
	}
	output, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		input.Close()
		return nil, errors.New("无法打开 Windows 控制台输出")
	}
	return &terminal{output, input, bufio.NewReader(input), ctx}, nil
}
func (t *terminal) close() { t.f.Close(); t.input.Close() }

// Win32 INPUT_RECORD with its KEY_EVENT_RECORD union member.
type consoleEvent struct {
	kind, padding           uint16
	down                    int32
	repeat, key, scan, char uint16
	controls                uint32
}

var readConsoleInput = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReadConsoleInputW")

func (t *terminal) password(ctx context.Context, label string) (password string, err error) {
	h := windows.Handle(t.input.Fd())
	var original uint32
	if err = windows.GetConsoleMode(h, &original); err != nil {
		return "", err
	}
	mode := (original | windows.ENABLE_PROCESSED_INPUT) &^ (windows.ENABLE_ECHO_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_VIRTUAL_TERMINAL_INPUT)
	if err = windows.SetConsoleMode(h, mode); err != nil {
		return "", err
	}
	defer func() {
		if e := windows.SetConsoleMode(h, original); e != nil {
			password = ""
			err = errors.Join(err, e)
		}
	}()
	if _, err = fmt.Fprintf(t.f, "%s（不回显）: ", label); err != nil {
		return "", err
	}
	var secret []uint16
	defer func() { clear(secret) }()
	for ctx.Err() == nil {
		status, e := windows.WaitForSingleObject(h, 100)
		if e != nil {
			return "", e
		}
		if status == uint32(windows.WAIT_TIMEOUT) {
			continue
		}
		var event consoleEvent
		var count uint32
		ok, _, e := readConsoleInput.Call(uintptr(h), uintptr(unsafe.Pointer(&event)), 1, uintptr(unsafe.Pointer(&count)))
		if ok == 0 {
			return "", e
		}
		if count == 0 || event.kind != 1 || event.down == 0 || event.char == 0 {
			continue
		}
		switch event.char {
		case '\r', '\n':
			fmt.Fprintln(t.f)
			if len(secret) == 0 {
				return "", errors.New("密码不能为空")
			}
			return string(utf16.Decode(secret)), nil
		case 3, 26:
			return "", errors.New("密码输入已取消")
		case '\b':
			for i := uint16(0); i < event.repeat && len(secret) > 0; i++ {
				last := len(secret) - 1
				if last > 0 && utf16.IsSurrogate(rune(secret[last])) && utf16.DecodeRune(rune(secret[last-1]), rune(secret[last])) != 0xfffd {
					last--
				}
				clear(secret[last:])
				secret = secret[:last]
			}
		default:
			for i := uint16(0); i < event.repeat; i++ {
				secret = append(secret, event.char)
			}
		}
	}
	return "", errors.New("密码输入已取消")
}
