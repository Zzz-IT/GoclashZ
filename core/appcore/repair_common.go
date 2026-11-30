//go:build windows

package appcore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"goclashz/core/clash"
	"goclashz/core/logger"
	"goclashz/core/runtimeassets"
	"goclashz/core/sys"
	"goclashz/core/utils"
)

// CommonRepairStep 是「常见问题修复」中单项动作的结果。
type CommonRepairStep struct {
	// Key 是稳定标识，前端按它决定文案（不解析 Detail）。
	Key string `json:"key"`
	// OK 表示这一项没有出错（「无需处理」也算成功）。
	OK bool `json:"ok"`
	// Detail 是给人看的一句话结论。
	Detail string `json:"detail"`
}

// CommonRepairResult 是一次「常见问题修复」的汇总。
type CommonRepairResult struct {
	OK    bool               `json:"ok"`
	Steps []CommonRepairStep `json:"steps"`
}

const (
	// repairStaleLockAge 与 core/clash 的跨进程锁陈旧回收口径保持一致。
	repairStaleLockAge = 30 * time.Second
	// repairStagingLeftoverAge 让修复不会误删正在进行的组件更新拷贝。
	repairStagingLeftoverAge = 5 * time.Minute
	// repairAssetsBudget 是资产自检/修复的时间预算。
	repairAssetsBudget = 60 * time.Second
)

// RepairCommonIssues 一键处理几类"常规问题"，每一步都幂等、可重复执行，
// 单步失败不中断后续步骤，最终按项汇报结果。
//
// 覆盖范围（都是实际发生过、且不需要用户决策的自愈动作）：
//  1. 残留 TUN 幽灵设备节点（CM_PROB_PHANTOM，会让 wintun 建不出网卡）；
//  2. 内核 / Wintun 资产缺失或损坏（从内置 seed 修复，不动用户手改过的内核）；
//  3. 内核没在跑却残留的系统代理；
//  4. 崩溃遗留的跨进程资产锁文件；
//  5. staging 里的过期临时副本。
func RepairCommonIssues() CommonRepairResult {
	steps := make([]CommonRepairStep, 0, 5)
	add := func(key string, ok bool, format string, args ...any) {
		detail := fmt.Sprintf(format, args...)
		steps = append(steps, CommonRepairStep{Key: key, OK: ok, Detail: detail})
		level := "warn"
		if ok {
			level = "info"
		}
		logger.AppLogs.Add(logger.LogEntry{
			Type:    logger.NormalizeLevel(level),
			Source:  logger.LogSourceApp,
			Payload: fmt.Sprintf("常规问题修复[%s]: %s", key, detail),
			Time:    time.Now().Format("15:04:05"),
		})
	}

	// 1. TUN 幽灵设备节点
	device := tunDeviceNameOrDefault()
	if n, err := sys.PurgePhantomWintunDevices(device); err != nil {
		add("tun-phantom", false, "清理残留 TUN 设备节点失败: %v", err)
	} else if n > 0 {
		add("tun-phantom", true, "已清理 %d 个残留 TUN 设备节点", n)
	} else {
		add("tun-phantom", true, "没有残留的 TUN 设备节点")
	}

	// 2. 运行组件：只修缺失/损坏，不覆盖用户手动换过的内核
	ctx, cancel := context.WithTimeout(context.Background(), repairAssetsBudget)
	defer cancel()
	status, err := runtimeassets.EnsureReady(ctx, runtimeassets.RequireTun, runtimeassets.RepairInvalid)
	switch {
	case err != nil:
		add("assets", false, "运行组件修复未完成: %v", err)
	case status.CoreReady && status.WintunReady:
		add("assets", true, "内核与 Wintun 驱动均可用")
	default:
		missing := make([]string, 0, 2)
		if !status.CoreReady {
			missing = append(missing, "内核")
		}
		if !status.WintunReady {
			missing = append(missing, "Wintun 驱动")
		}
		add("assets", false, "仍不可用: %s", strings.Join(missing, "、"))
	}

	// 3. 残留系统代理：只有内核没在跑时才收，避免打断正在工作的代理
	if clash.IsRunning() {
		add("system-proxy", true, "内核运行中，未改动系统代理")
	} else if err := sys.DisableSystemProxy(); err != nil {
		add("system-proxy", false, "清理残留系统代理失败: %v", err)
	} else {
		add("system-proxy", true, "已清理残留的系统代理设置")
	}

	// 4. 崩溃遗留的跨进程资产锁
	if n, err := removeStaleAssetLocks(); err != nil {
		add("stale-locks", false, "清理资产锁失败: %v", err)
	} else if n > 0 {
		add("stale-locks", true, "已清理 %d 个过期资产锁", n)
	} else {
		add("stale-locks", true, "没有过期资产锁")
	}

	// 5. staging 里的过期副本
	if n, err := removeStaleStagingFiles(); err != nil {
		add("staging", false, "清理暂存目录失败: %v", err)
	} else if n > 0 {
		add("staging", true, "已清理 %d 个过期暂存文件", n)
	} else {
		add("staging", true, "暂存目录干净")
	}

	result := CommonRepairResult{OK: true, Steps: steps}
	for _, step := range steps {
		if !step.OK {
			result.OK = false
			break
		}
	}
	return result
}

// tunDeviceNameOrDefault 读取 TUN 设置里的设备名，失败时退回内置默认值。
func tunDeviceNameOrDefault() string {
	if cfg, err := clash.GetTunConfig(); err == nil && cfg != nil {
		if name := strings.TrimSpace(cfg.Device); name != "" {
			return name
		}
	}
	return clash.GetDefaultTunConfig().Device
}

// removeStaleAssetLocks 清理 runtime 目录下超过 repairStaleLockAge 的 .asset-*.lock。
func removeStaleAssetLocks() (int, error) {
	dir := utils.GetRuntimeDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, ".asset-") || !strings.HasSuffix(name, ".lock") {
			continue
		}
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) < repairStaleLockAge {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err == nil {
			removed++
		}
	}
	return removed, nil
}

// removeStaleStagingFiles 清理 staging 目录里超过 repairStagingLeftoverAge 的残留副本。
func removeStaleStagingFiles() (int, error) {
	dir := filepath.Join(utils.GetDataDir(), "staging")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) < repairStagingLeftoverAge {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err == nil {
			removed++
		}
	}
	return removed, nil
}
