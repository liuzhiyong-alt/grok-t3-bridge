package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const releasesPath = "repos/liuzhiyong-alt/grok-t3-bridge/releases/"

var errGitHub = errors.New("无法读取私有发布包，请确认 GitHub CLI 已登录并有仓库读取权限")

// githubCommand 只调用已安装的 GitHub CLI，不读取、保存或转交令牌。
func githubCommand(ctx context.Context, endpoint, accept string) (*exec.Cmd, error) {
	paths := []string{"/opt/homebrew/bin/gh", "/usr/local/bin/gh"}
	if runtime.GOOS == "windows" {
		paths = nil
		for _, key := range []string{"ProgramFiles", "LOCALAPPDATA"} {
			if root := os.Getenv(key); filepath.IsAbs(root) {
				paths = append(paths, filepath.Join(root, "GitHub CLI", "gh.exe"), filepath.Join(root, "Programs", "GitHub CLI", "gh.exe"))
			}
		}
	}
	for _, path := range paths {
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
			cmd := exec.CommandContext(ctx, path, "api", "--hostname", "github.com", "-H", "Accept: "+accept, releasesPath+endpoint)
			cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_PAGER=cat")
			hideConsole(cmd)
			return cmd, nil
		}
	}
	return nil, errors.New("请安装 GitHub CLI 并登录有仓库权限的账号")
}

// githubRelease 限制元数据体积，只接收正式版本和 GitHub 提供的 SHA-256。
func githubRelease(parent context.Context) (Release, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	cmd, err := githubCommand(ctx, "latest", "application/vnd.github+json")
	if err != nil {
		return Release{}, err
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return Release{}, err
	}
	if cmd.Start() != nil {
		return Release{}, errGitHub
	}
	raw, err := io.ReadAll(io.LimitReader(pipe, maxFeedSize+1))
	pipe.Close()
	if cmd.Wait() != nil || err != nil || len(raw) > maxFeedSize {
		return Release{}, errGitHub
	}
	return parseRelease(raw)
}

// parseRelease 将 GitHub API 的资产信息绑定到版本和规范名称。
func parseRelease(raw []byte) (Release, error) {
	var body struct {
		Tag               string `json:"tag_name"`
		Notes             string `json:"body"`
		URL               string `json:"html_url"`
		Draft, Prerelease bool
		Assets            []struct {
			Name, Digest string
			URL          string `json:"browser_download_url"`
			ID, Size     int64
		}
	}
	if json.Unmarshal(raw, &body) != nil || body.Draft || body.Prerelease || !validVersion(body.Tag) || !strings.HasPrefix(body.Tag, "v") {
		return Release{}, errors.New("GitHub 发布信息无效")
	}
	r := Release{Version: strings.TrimPrefix(body.Tag, "v"), Notes: body.Notes, URL: body.URL, Assets: map[string]Asset{}}
	for _, a := range body.Assets {
		if digest, ok := strings.CutPrefix(a.Digest, "sha256:"); ok {
			r.Assets[a.Name] = Asset{ID: a.ID, URL: a.URL, Size: a.Size, SHA256: digest}
		}
	}
	return r, nil
}

// packageReader 私有包只按官方资产 ID 下载，失败时关闭管道、回收进程。
func (m *Manager) packageReader(ctx context.Context, a Asset) (io.ReadCloser, func() error, error) {
	if !m.source.github {
		c := m.source.client(m.transport, 0)
		resp, err := m.source.request(ctx, c, a.URL)
		if err != nil {
			return nil, nil, err
		}
		if resp.StatusCode != 200 || resp.ContentLength >= 0 && resp.ContentLength != a.Size {
			resp.Body.Close()
			return nil, nil, fmt.Errorf("下载响应不符 HTTP %d", resp.StatusCode)
		}
		return resp.Body, func() error { c.CloseIdleConnections(); return nil }, nil
	}
	cmd, err := githubCommand(ctx, "assets/"+strconv.FormatInt(a.ID, 10), "application/octet-stream")
	if err != nil {
		return nil, nil, err
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if cmd.Start() != nil {
		return nil, nil, errGitHub
	}
	stream := &assetStream{ReadCloser: pipe, cmd: cmd}
	return stream, stream.Close, nil
}

type assetStream struct {
	io.ReadCloser
	cmd *exec.Cmd
}

// Close 同时检查命令退出状态，避免将不完整的响应视为成功。
func (s *assetStream) Close() error {
	if s.cmd == nil {
		return nil
	}
	s.ReadCloser.Close()
	err := s.cmd.Wait()
	s.cmd = nil
	if err != nil {
		return errGitHub
	}
	return nil
}
