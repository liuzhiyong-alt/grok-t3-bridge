package desktop

import (
	"bytes"
	"image/png"
	"net/http/httptest"
	"testing"
)

// TestPigeonAssets 检查侧栏实际响应及菜单栏状态优先级，避免资源缺失或状态混淆。
func TestPigeonAssets(t *testing.T) {
	h := new(host)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/pigeon.png", nil))
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || !bytes.Contains(index, []byte("/pigeon.png")) {
		t.Fatal("未加载侧栏送信鸽")
	}
	if _, err := png.Decode(w.Body); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, data := range [][]byte{trayImage(false, false), trayImage(false, true), trayImage(true, false)} {
		im, err := png.Decode(bytes.NewReader(data))
		if err != nil || im.Bounds().Dx() != 44 || im.Bounds().Dy() != 44 || seen[string(data)] {
			t.Fatal("菜单栏资源无效或重复")
		}
		seen[string(data)] = true
	}
	if !bytes.Equal(trayImage(true, true), trayOffline) {
		t.Fatal("异常提示应优先于待办")
	}
}
