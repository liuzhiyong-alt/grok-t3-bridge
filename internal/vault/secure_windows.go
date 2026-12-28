// Package vault 通过当前用户 DPAPI 保护 Windows 凭据。
package vault

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/gateway"
	"golang.org/x/sys/windows"
)

// protect 密文仅能由本机用户解密，不允许弹出系统交互框。
func protect(data []byte, encrypt bool) ([]byte, error) {
	if len(data) == 0 || len(data) > 1<<20 {
		return nil, errors.New("凭据长度异常")
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, errors.New("Windows 凭据保护不可用")
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	buf := unsafe.Slice(out.Data, out.Size)
	defer clear(buf)
	return append([]byte(nil), buf...), nil
}

// Get 仅在首次未配置时返回空值，损坏的凭据不自动覆盖。
func Get(key string, v any) error {
	raw, err := os.ReadFile(filepath.Join(gateway.Home(), key+".dpapi"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	plain, err := protect(raw, false)
	if err != nil {
		return err
	}
	defer clear(plain)
	return json.Unmarshal(plain, v)
}

// Set 先加密再原子替换，nil 表示撤销授权。
func Set(key string, v any) error {
	path := filepath.Join(gateway.Home(), key+".dpapi")
	if v == nil {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	plain, err := json.Marshal(v)
	if err != nil {
		return err
	}
	defer clear(plain)
	data, err := protect(plain, true)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(gateway.Home(), ".vault-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Prompt 使用系统通用凭据对话框的密码框，不保存到凭据管理器。
func Prompt(label string) string {
	type info struct {
		Size             uint32
		Parent           windows.Handle
		Message, Caption *uint16
		Banner           windows.Handle
	}
	msg, _ := windows.UTF16PtrFromString(label + "，请粘贴在密码栏。")
	caption, _ := windows.UTF16PtrFromString("Grok T3 Bridge")
	ui := info{Message: msg, Caption: caption}
	ui.Size = uint32(unsafe.Sizeof(ui))
	var user [514]uint16
	copy(user[:], windows.StringToUTF16("Bridge"))
	var password [257]uint16
	defer clear(password[:])
	const flags = 0x40000 | 0x80 | 0x2 | 0x100000
	proc := windows.NewLazySystemDLL("credui.dll").NewProc("CredUIPromptForCredentialsW")
	code, _, _ := proc.Call(uintptr(unsafe.Pointer(&ui)), uintptr(unsafe.Pointer(caption)), 0, 0, uintptr(unsafe.Pointer(&user[0])), uintptr(len(user)), uintptr(unsafe.Pointer(&password[0])), uintptr(len(password)), 0, flags)
	if code != 0 {
		return ""
	}
	return windows.UTF16ToString(password[:])
}

// Confirm 使用默认取消的原生对话框。
func Confirm(label string) bool {
	msg, _ := windows.UTF16PtrFromString(label)
	title, _ := windows.UTF16PtrFromString("Grok T3 Bridge")
	answer, _ := windows.MessageBox(0, msg, title, windows.MB_YESNO|windows.MB_DEFBUTTON2)
	return answer == 6 // Win32 IDYES
}
