//go:build windows

package main

import (
	"os"
	"path/filepath"

	jsonv2 "encoding/json/v2"

	"goclashz/core/logger"
	"goclashz/core/sys"
	"goclashz/core/utils"
)

// 窗口几何持久化：桌面应用每次启动都回到默认大小/位置是很具体的体验损耗，
// 尤其外接屏用户。这里只记位置与尺寸，不记最大化/全屏（与 v2 行为一致）。
const windowGeometryFile = "window.json"

func windowGeometryPath() string {
	return filepath.Join(utils.GetRuntimeDir(), windowGeometryFile)
}

// saveWindowGeometry 在隐藏/退出前把当前窗口矩形写盘；失败只记日志。
func (a *App) saveWindowGeometry() {
	if a == nil || a.win == nil {
		return
	}
	// 最大化/最小化/全屏时的 Size()/Position() 不是"用户摆好的普通窗口"：
	// 最大化会给出 (-8,-8) 加整屏尺寸，存下来下次就成了一个歪在屏幕外的大窗口。
	// 这些状态下不覆盖已有的记忆，保留上一次的普通窗口矩形。
	if a.win.IsMaximised() || a.win.IsMinimised() || a.win.IsFullscreen() {
		return
	}

	width, height := a.win.Size()
	x, y := a.win.Position()
	if width <= 0 || height <= 0 {
		return
	}

	data, err := jsonv2.Marshal(sys.WindowRect{X: x, Y: y, Width: width, Height: height})
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(windowGeometryPath()), 0755); err != nil {
		return
	}
	if err := utils.WriteFileAtomic(windowGeometryPath(), data, 0644); err != nil {
		logger.Warnf("保存窗口位置失败: %v", err)
	}
}

// restoreWindowGeometry 在窗口创建后、显示前恢复上次的矩形。
// 读不到或数据不可用时静默沿用默认尺寸，绝不因为一个记忆文件挡住启动。
func (a *App) restoreWindowGeometry() {
	if a == nil || a.win == nil {
		return
	}
	data, err := os.ReadFile(windowGeometryPath())
	if err != nil {
		return
	}

	var rect sys.WindowRect
	if err := jsonv2.Unmarshal(data, &rect); err != nil {
		return
	}
	if rect.Width <= 0 || rect.Height <= 0 {
		return
	}

	rect = sys.ClampWindowRect(rect)
	a.win.SetSize(rect.Width, rect.Height)
	a.win.SetPosition(rect.X, rect.Y)
}
