//go:build windows

package sys

// WindowRect 是窗口在虚拟屏幕坐标系下的位置与尺寸。
type WindowRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

const (
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	// minVisibleEdge 是窗口恢复时至少要有这么多像素落在可见区域里，
	// 否则视为"跑到屏幕外了"（拔掉副屏、分辨率变小都会出现）。
	minVisibleEdge = 160
)

var procGetSystemMetrics = user32.NewProc("GetSystemMetrics")

// VirtualScreen 返回整个虚拟屏幕（所有显示器合并）的矩形。
func VirtualScreen() WindowRect {
	width, _, _ := procGetSystemMetrics.Call(smCXVirtualScreen)
	height, _, _ := procGetSystemMetrics.Call(smCYVirtualScreen)
	x, _, _ := procGetSystemMetrics.Call(smXVirtualScreen)
	y, _, _ := procGetSystemMetrics.Call(smYVirtualScreen)
	return WindowRect{X: int(int32(x)), Y: int(int32(y)), Width: int(int32(width)), Height: int(int32(height))}
}

// ClampWindowRect 把要恢复的窗口矩形夹回可见范围。
//
// 只在"完全看不见"时才整体搬回，其余情况保留用户原来的位置——
// 拔掉副屏后窗口 X 是负数很常见，粗暴夹到 0 会让人以为程序改了窗口记忆。
func ClampWindowRect(rect WindowRect) WindowRect {
	return clampToScreen(rect, VirtualScreen())
}

// clampToScreen 是 ClampWindowRect 的纯逻辑部分（便于单测）。
func clampToScreen(rect, screen WindowRect) WindowRect {
	if screen.Width <= 0 || screen.Height <= 0 {
		return rect
	}

	// 先夹尺寸再判位置：尺寸超过当前屏幕时（换了小屏），按原尺寸居中会把窗口
	// 又推出去一截。
	if rect.Width > screen.Width {
		rect.Width = screen.Width
	}
	if rect.Height > screen.Height {
		rect.Height = screen.Height
	}

	visibleRight := rect.X + rect.Width - minVisibleEdge
	visibleBottom := rect.Y + rect.Height - minVisibleEdge
	horizontallyLost := visibleRight < screen.X || rect.X+minVisibleEdge > screen.X+screen.Width
	verticallyLost := visibleBottom < screen.Y || rect.Y+minVisibleEdge > screen.Y+screen.Height

	if horizontallyLost {
		rect.X = screen.X + (screen.Width-rect.Width)/2
	}
	if verticallyLost {
		rect.Y = screen.Y + (screen.Height-rect.Height)/2
	}
	return rect
}
