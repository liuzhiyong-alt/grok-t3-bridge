package update

import (
	"fmt"
	"strings"
	"testing"
)

// TestReleaseBinding 拒绝预发布、跨版本、跨仓库及缺失摘要的安装包。
func TestReleaseBinding(t *testing.T) {
	s, err := newSource(Config{})
	if err != nil {
		t.Fatal(err)
	}
	name := platformAsset("darwin", "arm64")
	raw := fmt.Sprintf(`{"tag_name":"v0.2.0","prerelease":false,"assets":[{"id":123,"name":"%s","browser_download_url":"https://github.com/liuzhiyong-alt/grok-t3-bridge/releases/download/v0.2.0/%s","size":1234,"digest":"sha256:%s"}]}`, name, name, strings.Repeat("a", 64))
	for _, tc := range []struct {
		from, to string
		valid    bool
	}{
		{"", "", true}, {"false", "true", false}, {"download/v0.2", "download/v0.3", false}, {"liuzhiyong-alt/", "somebody/", false}, {"sha256:", "md5:", false}, {"123,", "0,", false},
	} {
		r, e := parseRelease([]byte(strings.Replace(raw, tc.from, tc.to, 1)))
		if e == nil {
			_, e = s.asset(r, name)
		}
		if (e == nil) != tc.valid {
			t.Fatalf("替换 %q 后结果异常 %v", tc.from, e)
		}
	}
}
