//go:build windows

package appcore

type EventSink interface {
	Emit(name string, args ...any)
}

const (
	EventClashExited     = "clash-exited"
	EventUpdateProgress  = "update-progress"
	EventTrafficMetrics  = "traffic-metrics"
	EventBehaviorChanged = "behavior-changed"
	EventCoreRestarted   = "core-restarted"
	EventStateSync       = "app-state-sync"
	EventNotifyError     = "notify-error"
	EventLogMessage      = "log-message"
	EventNotification    = "app-notification"
	// EventTunStage 把「TUN 启动到哪一步」推给 UI：内核正在起、网卡正在建。
	// 用户能看到的只有"启动中"，而这个动作最长要几十秒，没有阶段就只能干等。
	EventTunStage = "tun-stage"
)

// TUN 启动阶段的稳定标识（前端据此本地化，不解析文案）。
const (
	TunStageHelper = "helper" // 正在准备后台服务
	TunStageCore   = "core"   // 内核已启动，等待网卡出现
	TunStageReady  = "ready"  // 网卡已就绪
)

// Notification is the stable user-facing event payload. Legacy notify-error
// remains available during migration for older frontends.
type Notification struct {
	Level   string `json:"level"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Source  string `json:"source"`
}
