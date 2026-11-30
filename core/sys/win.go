//go:build windows

package sys

import (
	"context"
	"time"
	"unsafe"

	syswin "golang.org/x/sys/windows"
)

var (
	user32                  = syswin.NewLazySystemDLL("user32.dll")
	procFindWindow          = user32.NewProc("FindWindowW")
	procShowWindow          = user32.NewProc("ShowWindow")
	procBringWindowToTop    = user32.NewProc("BringWindowToTop")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procGetForegroundWindow = user32.NewProc("GetForegroundWindow")
	procIsWindowVisible     = user32.NewProc("IsWindowVisible")
	procIsIconic            = user32.NewProc("IsIconic")
	procFlashWindowEx       = user32.NewProc("FlashWindowEx")
)

// FLASHWINFO 结构体，用于配置闪烁行为
type FLASHWINFO struct {
	CbSize    uint32
	Hwnd      syswin.Handle
	DwFlags   uint32
	UCount    uint32
	DwTimeout uint32
}

const (
	FLASHW_STOP      = 0x00000000
	FLASHW_CAPTION   = 0x00000001
	FLASHW_TRAY      = 0x00000002
	FLASHW_ALL       = 0x00000003
	FLASHW_TIMERNOFG = 0x0000000C

	SW_HIDE    = 0
	SW_RESTORE = 9
)

type MainWindowState struct {
	Hwnd       uintptr
	Visible    bool
	Minimized  bool
	Foreground bool
}

// sleepCtx 是可取消的 sleep：等待期间 ctx 到期会立即返回 false。
//
// SCM / 提权 / 窗口等待路径上原来一律用裸 time.Sleep，既不可取消也不可观测
// （F-A0-05）；需要等待的地方统一改走这里，并在返回 false 时让上层给出
// "等待被取消" 的明确错误，而不是继续傻等。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if ctx == nil || d <= 0 {
		if d > 0 {
			time.Sleep(d)
		}
		return ctx == nil || ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// FindMainWindow 根据窗口标题查找主窗口句柄
func FindMainWindow() uintptr {
	windowName, _ := syswin.UTF16PtrFromString("GoclashZ")
	hwnd, _, _ := procFindWindow.Call(0, uintptr(unsafe.Pointer(windowName)))
	return hwnd
}

func GetMainWindowState() MainWindowState {
	hwnd := FindMainWindow()
	if hwnd == 0 {
		return MainWindowState{}
	}

	isVisible, _, _ := procIsWindowVisible.Call(hwnd)
	isMinimized, _, _ := procIsIconic.Call(hwnd)
	fgHwnd, _, _ := procGetForegroundWindow.Call()

	return MainWindowState{
		Hwnd:       hwnd,
		Visible:    isVisible != 0,
		Minimized:  isMinimized != 0,
		Foreground: hwnd == fgHwnd,
	}
}

// IsMainWindowShowing 检查主窗口是否正在显示（非隐藏且非最小化）
func IsMainWindowShowing() bool {
	s := GetMainWindowState()
	return s.Hwnd != 0 && s.Visible && !s.Minimized
}

// StopTaskbarFlash 强行重置任务栏闪烁状态
func StopTaskbarFlash(hwnd uintptr) {
	if hwnd == 0 {
		return
	}

	finfo := FLASHWINFO{
		CbSize:    uint32(unsafe.Sizeof(FLASHWINFO{})),
		Hwnd:      syswin.Handle(hwnd),
		DwFlags:   FLASHW_STOP,
		UCount:    0,
		DwTimeout: 0,
	}
	procFlashWindowEx.Call(uintptr(unsafe.Pointer(&finfo)))
}

// FocusWindow 将窗口暴力拉到最前台并获取焦点
func FocusWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}

	// 先恢复窗口，覆盖隐藏、最小化等状态
	procShowWindow.Call(hwnd, SW_RESTORE)

	// 尽量置顶并转移焦点
	procBringWindowToTop.Call(hwnd)
	procSetForegroundWindow.Call(hwnd)
}

// FlashWindowTwice 执行标准化的“快速”闪烁并自动清理
func FlashWindowTwice(hwnd uintptr) {
	if hwnd == 0 {
		return
	}

	// 1. 先清一次旧状态
	StopTaskbarFlash(hwnd)

	// 2. 节奏加快 (150ms)，次数 2 次，针对 TRAY 闪烁
	finfo := FLASHWINFO{
		CbSize:    uint32(unsafe.Sizeof(FLASHWINFO{})),
		Hwnd:      syswin.Handle(hwnd),
		DwFlags:   FLASHW_TRAY,
		UCount:    2,
		DwTimeout: 150,
	}
	procFlashWindowEx.Call(uintptr(unsafe.Pointer(&finfo)))

	// 3. 延时等待闪烁动作完成，然后强制清空状态位。
	//    用 AfterFunc 而不是 go + time.Sleep：少一个常驻 goroutine，
	//    也没有一处无法取消的 Sleep 阻塞点（F-A0-05）。
	time.AfterFunc(800*time.Millisecond, func() { StopTaskbarFlash(hwnd) })
}

// WaitMainWindowHandle 等待主窗口句柄出现（带重试，最多约 300ms）
func WaitMainWindowHandle() uintptr {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	return WaitMainWindowHandleCtx(ctx)
}

// WaitMainWindowHandleCtx 是 WaitMainWindowHandle 的可取消版本。
func WaitMainWindowHandleCtx(ctx context.Context) uintptr {
	for i := 0; i < 10; i++ {
		if hwnd := FindMainWindow(); hwnd != 0 {
			return hwnd
		}
		if !sleepCtx(ctx, 30*time.Millisecond) {
			return 0
		}
	}
	return 0
}

// FocusMainWindowAndFlashTwiceWin32Only 供单实例碰撞时使用的纯 Win32 唤醒入口
func FocusMainWindowAndFlashTwiceWin32Only() {
	hwnd := WaitMainWindowHandle()
	if hwnd == 0 {
		return
	}

	FocusWindow(hwnd)
	FlashWindowTwice(hwnd)
}

// SafeHideMainWindowWin32 安全且彻底地隐藏主窗口
// 针对 Windows 系统底层机制：当由父进程（如开机自启 Run 注册表由 explorer 启动）传入 STARTF_USESHOWWINDOW 时，
// 系统会在进程首次调用 ShowWindow 时忽略传入的 nCmdShow（即使传入 SW_HIDE 也被系统强转为 SW_SHOWNORMAL）。
// 通过多次调用 ShowWindow(hwnd, SW_HIDE) 消费掉系统默认的 STARTUPINFO 显示参数并强制隐藏。
func SafeHideMainWindowWin32() {
	hwnd := WaitMainWindowHandle()
	if hwnd == 0 {
		return
	}
	HideWindowWin32(hwnd)
}

// HideWindowWin32 用纯 Win32 直接隐藏指定窗口，不经过 WebView2。
//
// 关闭按钮要用它而不是框架的 Window.Hide()：后者内部是 InvokeSync(ShowWindow +
// WebView2 put_IsVisible(FALSE))，是一次跨线程的同步往返，WebView2 一时不响应就会
// 把 UI 线程占住数秒，窗口随即被系统判成「未响应」。ShowWindow 本身是毫秒级的，
// WebView2 的可见性不需要单独关闭——下次 ShowMainWindow 会重新置为可见。
func HideWindowWin32(hwnd uintptr) {
	if hwnd == 0 {
		return
	}

	// 连续调用 ShowWindow(SW_HIDE)
	// 第 1 次：消费掉 STARTUPINFO 中的 wShowWindow
	// 第 2 次：确保真实执行 SW_HIDE
	procShowWindow.Call(hwnd, uintptr(SW_HIDE))
	procShowWindow.Call(hwnd, uintptr(SW_HIDE))
}

// EnsureMainWindowHiddenSilently 在后台守护短时间，确保静默启动时不被偶发系统事件或渲染初始化唤醒窗口
func EnsureMainWindowHiddenSilently(shouldStayHidden func() bool) {
	EnsureMainWindowHiddenSilentlyCtx(context.Background(), shouldStayHidden)
}

// EnsureMainWindowHiddenSilentlyCtx 是可取消版本（F-A0-05）：
// ctx 到期立即停止守护，不再固定睡满整段节奏且无法中断。
func EnsureMainWindowHiddenSilentlyCtx(ctx context.Context, shouldStayHidden func() bool) {
	go func() {
		checkIntervals := []time.Duration{
			50 * time.Millisecond,
			100 * time.Millisecond,
			200 * time.Millisecond,
			350 * time.Millisecond,
			600 * time.Millisecond,
			1000 * time.Millisecond,
		}
		for _, interval := range checkIntervals {
			if !sleepCtx(ctx, interval) {
				return
			}
			if shouldStayHidden != nil && !shouldStayHidden() {
				return
			}
			hwnd := FindMainWindow()
			if hwnd != 0 {
				procShowWindow.Call(hwnd, uintptr(SW_HIDE))
			}
		}
	}()
}
