//go:build windows

package sys

import (
	"strconv"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// webView2ClientKey 是 Edge WebView2 Runtime 在注册表里的固定客户端 GUID。
const webView2ClientKey = `Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`

// GetWebView2Version 读取本机 WebView2 运行时的版本（如 "158.0.4370.45"）。
//
// 三处来源按顺序尝试：机器级（64 位视图）、机器级（32 位视图）、当前用户级。
// 都读不到时返回空字符串——调用方据此提示"未安装运行时"，而不是当成错误。
func GetWebView2Version() string {
	candidates := []struct {
		root registry.Key
		path string
	}{
		{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\` + webView2ClientKey},
		{registry.LOCAL_MACHINE, `SOFTWARE\` + webView2ClientKey},
		{registry.CURRENT_USER, `SOFTWARE\` + webView2ClientKey},
	}

	for _, candidate := range candidates {
		key, err := registry.OpenKey(candidate.root, candidate.path, registry.READ)
		if err != nil {
			continue
		}
		value, _, err := key.GetStringValue("pv")
		key.Close()
		if err != nil {
			continue
		}
		if version := strings.TrimSpace(value); version != "" {
			return version
		}
	}
	return ""
}

// WebView2Major 返回版本号的主版本号；无法解析时返回 0。
func WebView2Major(version string) int {
	head, _, _ := strings.Cut(strings.TrimSpace(version), ".")
	major, err := strconv.Atoi(head)
	if err != nil || major < 0 {
		return 0
	}
	return major
}
