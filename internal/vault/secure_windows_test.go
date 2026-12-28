package vault

import (
	"bytes"
	"testing"
)

// TestWindowsProtection 在 Windows 运行器上验证真实 DPAPI 往返和篡改拒绝。
func TestWindowsProtection(t *testing.T) {
	plain := []byte("bridge local protection test")
	sealed, err := protect(plain, true)
	if err != nil || bytes.Contains(sealed, plain) {
		t.Fatal("加密失败", err)
	}
	opened, err := protect(sealed, false)
	if err != nil || !bytes.Equal(plain, opened) {
		t.Fatal("解密失败", err)
	}
	sealed[len(sealed)-1] ^= 1
	if _, err = protect(sealed, false); err == nil {
		t.Fatal("未检测到密文损坏")
	}
}
