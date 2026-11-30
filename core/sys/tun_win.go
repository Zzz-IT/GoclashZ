//go:build windows

package sys

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"goclashz/core/utils"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func GetWintunPath() string {
	return filepath.Join(utils.GetCoreBinDir(), "wintun.dll")
}

func IsWintunInstalled() bool {
	path := GetWintunPath()
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}

	// 校验1：大小在合理范围内 (32KB ~ 5MB)，防止 0 字节损坏文件
	if info.Size() < 32*1024 || info.Size() > 5*1024*1024 {
		return false
	}

	// 校验2：验证 PE 文件的特征码 (MZ 标识)
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	header := make([]byte, 2)
	if _, err := io.ReadFull(f, header); err != nil {
		return false
	}
	return header[0] == 'M' && header[1] == 'Z'
}

// ================= TUN 实际状态探测（只读） =================
//
// 这里的所有逻辑只「读」Windows 网络栈状态（适配器列表 + 路由表）：
//   - 绝不创建/删除/重启适配器
//   - 绝不修改系统路由、DNS 或防火墙
//
// TUN 资源的创建与回收都必须由 helper 服务负责（服务权限 + 独立生命周期），
// 主进程只负责如实观测：ActualTun 只能来自 ProbeTunAdapter 的成功结果，
// 不允许由 desired.Tun 推导。
//
// 适配器识别依据（真实环境）：
//   - 设备名来自 TUN 设置中的 device 字段（默认 "GOCLASHZ"，实际适配器可能带后缀，如 "GOCLASHZT"）
//   - 适配器描述由 mihomo/sing-tun 通过 Wintun 创建，为 "Meta Tunnel"
//
// 因此匹配顺序为：设备名精确匹配 > 设备名前缀匹配 > 描述关键字匹配。

var (
	// ErrTunAdapterNotFound 表示当前系统中不存在目标 TUN 适配器
	ErrTunAdapterNotFound = errors.New("tun_adapter_not_found")
	// ErrTunAdapterNotReady 表示适配器存在但不是 Up（驱动仍在初始化或已进入拆除流程）
	ErrTunAdapterNotReady = errors.New("tun_adapter_not_ready")
)

// tunAdapterDescriptionHints 是已知 TUN 适配器描述关键字（小写匹配）。
//
// 注意强弱之分：mihomo / sing-tun 会把描述**固定写成 "Meta Tunnel"**，这是"几乎可以确定是我们自己"的强信号；
// 而泛化的 "wintun" 会命中**其它 TUN 软件或系统残留**的适配器（实测出现过描述
// "Wintun Userspace Tunnel"、名字 "本地连接" 的无关设备）。弱信号只用于诊断提示，不能用来判定就绪。
var tunAdapterDescriptionHints = []string{"meta tunnel", "wintun"}

// tunAdapterStrongDescriptionHints 是可以据此判定"这是我们自己的 TUN"的描述（小写匹配）。
var tunAdapterStrongDescriptionHints = []string{"meta tunnel"}

// TunRouteInfo 是落在 TUN 适配器上的一条路由（只读快照，禁止据此清理系统路由）
type TunRouteInfo struct {
	Family      string `json:"family"`      // ipv4 / ipv6
	Destination string `json:"destination"` // CIDR
	NextHop     string `json:"nextHop,omitempty"`
	Metric      uint32 `json:"metric"`
}

// TunAdapterInfo 是 TUN 适配器的只读快照
type TunAdapterInfo struct {
	DeviceName  string         `json:"deviceName"`  // 适配器友好名（Alias）
	Description string         `json:"description"` // 适配器描述（Wintun 为 "Meta Tunnel"）
	IfIndex     uint32         `json:"ifIndex"`
	Luid        uint64         `json:"luid"`
	OperStatus  uint32         `json:"operStatus"`
	Up          bool           `json:"up"`
	Routes      []TunRouteInfo `json:"routes,omitempty"`
}

// Summary 返回用于日志/诊断的单行描述
func (i TunAdapterInfo) Summary() string {
	return fmt.Sprintf("device=%q desc=%q ifIndex=%d luid=%#x up=%v routes=%d",
		i.DeviceName, i.Description, i.IfIndex, i.Luid, i.Up, len(i.Routes))
}

// ProbeTunAdapter 只读探测目标 TUN 适配器是否真实存在且处于 Up 状态。
//
// deviceName 为空时只按描述关键字（Meta Tunnel / Wintun）匹配。
// 命中适配器时返回其 ifIndex / LUID 以及该接口上的路由只读快照。
// 成功返回 nil error 时才表示「TUN 实际处于就绪状态」。
func ProbeTunAdapter(deviceName string) (TunAdapterInfo, error) {
	addrs, err := listAdapters()
	if err != nil {
		return TunAdapterInfo{}, err
	}

	best, err := selectTunAdapter(addrs, deviceName)
	if err != nil {
		return best, err
	}

	best.Routes = probeTunRoutes(best.Luid, best.IfIndex)
	return best, nil
}

// TunAdapterBaseline 记录当前系统里所有适配器的 LUID 集合，用于「内核启动前后差集」判定。
func TunAdapterBaseline() map[uint64]struct{} {
	baseline := make(map[uint64]struct{})
	addrs, err := listAdapters()
	if err != nil {
		return baseline
	}
	for _, a := range addrs {
		baseline[a.luid] = struct{}{}
	}
	return baseline
}

// ProbeTunAdapterWithBaseline 在 ProbeTunAdapter 之外多一条兜底：
// **启动内核之后新出现**的 Wintun 适配器也认定为本程序的 TUN。
//
// 为什么必须要有这条：mips 栈（mihomo 自研 IP 栈，v1.19.31+）自己建网卡，描述是 Wintun
// 默认的 "Wintun Userspace Tunnel"、名字也不套用 tun.device（表现为「本地连接」），
// 与 gvisor/mixed 经 sing-tun 建出来的 "Meta Tunnel" 完全不同。只按描述认，就会把自家
// 网卡当成"别人的适配器"忽略掉，界面永远停在「启动中」——这正是 mips 下"卡住"的全部原因。
//
// 差集里只接受 Wintun 类描述，避免把启动期间冒出来的其它虚拟网卡算进来。
func ProbeTunAdapterWithBaseline(deviceName string, baseline map[uint64]struct{}) (TunAdapterInfo, error) {
	info, err := ProbeTunAdapter(deviceName)
	if err == nil || !errors.Is(err, ErrTunAdapterNotFound) || len(baseline) == 0 {
		return info, err
	}

	addrs, listErr := listAdapters()
	if listErr != nil {
		return info, err
	}

	best, found := selectNewWintunAdapter(addrs, baseline)
	if !found {
		return info, err
	}

	best.Routes = probeTunRoutes(best.Luid, best.IfIndex)
	if !best.Up {
		return best, fmt.Errorf("%w: %s（启动后新建的 Wintun 适配器，尚未 Up）", ErrTunAdapterNotReady, best.Summary())
	}
	return best, nil
}

// selectNewWintunAdapter 在「基线里没有 + 描述像 Wintun」的适配器里挑一块（Up 优先）。
// 抽成纯函数是为了可单测：这条兜底判据关系到"Ignored→卡启动中"的老毛病会不会回来。
func selectNewWintunAdapter(addrs []adapterEntry, baseline map[uint64]struct{}) (TunAdapterInfo, bool) {
	var best TunAdapterInfo
	found := false
	for _, a := range addrs {
		if _, existed := baseline[a.luid]; existed {
			continue
		}
		if !looksLikeWintunAdapter(a.description) {
			continue
		}
		candidate := TunAdapterInfo{
			DeviceName:  a.friendlyName,
			Description: a.description,
			IfIndex:     a.ifIndex,
			Luid:        a.luid,
			OperStatus:  a.operStatus,
			Up:          a.operStatus == uint32(windows.IfOperStatusUp),
		}
		// 同一时刻可能既有 Up 的也有 Down 的残留，优先取 Up。
		if !found || (candidate.Up && !best.Up) {
			best, found = candidate, true
		}
	}
	return best, found
}

// looksLikeWintunAdapter 判断描述是否属于 Wintun 建出来的隧道网卡（含 mips 的默认描述）。
func looksLikeWintunAdapter(description string) bool {
	d := strings.ToLower(strings.TrimSpace(description))
	if d == "" {
		return false
	}
	for _, hint := range tunAdapterDescriptionHints {
		if strings.Contains(d, hint) {
			return true
		}
	}
	return false
}

// selectTunAdapter 从适配器列表里挑出「本程序的 TUN」，判断不出就返回解释性错误。
//
// 抽成纯函数是为了可单测：真实 listAdapters 依赖系统状态，而"选优规则"才是历史事故的常发地。
//
// 选优规则（关键）：名字匹配组（精确 > 前缀）永远优先于描述匹配组，组内再优先 Up。
// 历史实现用 score*2+Up 做权重，导致「同名但 Down 的残留适配器」(8)
// 压过「名字带后缀且 Up 的真实适配器」(7)，探测永久失败 → ActualTun 永远 false。
//
// 描述匹配只接受强信号 "Meta Tunnel"（mihomo / sing-tun 写死的描述）。泛化的 "wintun"
// 命中的多为其它 TUN 软件或系统残留：认作自己的会造成两种错误 ——
//  1. 它 Down 时永远「未就绪」，内核根本没建出网卡也不会触发重启（2026-11-18 卡 46s）；
//  2. 它 Up 时探测"成功"，ActualTun 假阳性（界面显示已接管，实际流量没走 TUN）。
func selectTunAdapter(addrs []adapterEntry, deviceName string) (TunAdapterInfo, error) {
	var nameBest, descBest tunCandidate
	nameFound, descFound := false, false

	for _, a := range addrs {
		rank := rankTunAdapter(a.friendlyName, a.description, deviceName)
		if rank == rankNoMatch {
			continue
		}

		cur := tunCandidate{
			rank: rank,
			info: TunAdapterInfo{
				DeviceName:  a.friendlyName,
				Description: a.description,
				IfIndex:     a.ifIndex,
				Luid:        a.luid,
				OperStatus:  a.operStatus,
				Up:          a.operStatus == uint32(windows.IfOperStatusUp),
			},
		}

		if rank >= rankNamePrefix {
			if !nameFound || betterTunCandidate(cur, nameBest) {
				nameBest, nameFound = cur, true
			}
			continue
		}
		if !descFound || betterTunCandidate(cur, descBest) {
			descBest, descFound = cur, true
		}
	}

	var best TunAdapterInfo
	switch {
	case nameFound:
		best = nameBest.info
	case descFound:
		if !isStrongTunDescription(descBest.info.Description) {
			return TunAdapterInfo{}, fmt.Errorf("%w: device=%q（忽略不相关的 Wintun 适配器: %s）",
				ErrTunAdapterNotFound, deviceName, descBest.info.Summary())
		}
		best = descBest.info
	default:
		return TunAdapterInfo{}, fmt.Errorf("%w: device=%q", ErrTunAdapterNotFound, deviceName)
	}

	if !best.Up {
		return best, fmt.Errorf("%w: %s", ErrTunAdapterNotReady, best.Summary())
	}

	return best, nil
}

// tunCandidate 是一次探测中命中的适配器候选，rank 越大匹配越强。
type tunCandidate struct {
	info TunAdapterInfo
	rank int
}

// betterTunCandidate 比较同一匹配组内的两个候选：先比 Up，再比匹配强度。
//
// Up 优先于匹配强度是刻意的：Down 的适配器永远不可能让探测成功，选它只会把
// 「网卡已就绪」误判成「未就绪」——正是残留同名适配器遮蔽真实适配器的场景
// （Windows 遇到重名会给新适配器加后缀，于是「Down 的 GOCLASHZ」压过「Up 的 GOCLASHZT」）。
// 跨组时名字匹配仍然永远压过描述匹配，由调用方的分组逻辑保证。
func betterTunCandidate(a, b tunCandidate) bool {
	if a.info.Up != b.info.Up {
		return a.info.Up
	}
	return a.rank > b.rank
}

type adapterEntry struct {
	friendlyName string
	description  string
	ifIndex      uint32
	luid         uint64
	operStatus   uint32
}

// listAdapters 通过 GetAdaptersAddresses 读取适配器列表（只读）
func listAdapters() ([]adapterEntry, error) {
	const flags = windows.GAA_FLAG_SKIP_ANYCAST |
		windows.GAA_FLAG_SKIP_MULTICAST |
		windows.GAA_FLAG_SKIP_DNS_SERVER

	size := uint32(16 * 1024)
	var buf []byte
	var first *windows.IpAdapterAddresses
	loaded := false

	for attempt := 0; attempt < 4; attempt++ {
		buf = make([]byte, size)
		first = (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))

		err := windows.GetAdaptersAddresses(uint32(windows.AF_UNSPEC), flags, 0, first, &size)
		if err == nil {
			loaded = true
			break
		}
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			continue // size 已被 API 更新为所需大小，重试
		}
		return nil, fmt.Errorf("读取网络适配器列表失败: %w", err)
	}
	if !loaded || first == nil {
		return nil, errors.New("读取网络适配器列表失败: 缓冲区不足")
	}

	entries := make([]adapterEntry, 0, 8)
	for a := first; a != nil && a.Length > 0; a = a.Next {
		entries = append(entries, adapterEntry{
			friendlyName: windows.UTF16PtrToString(a.FriendlyName),
			description:  windows.UTF16PtrToString(a.Description),
			ifIndex:      a.IfIndex,
			luid:         a.Luid,
			operStatus:   a.OperStatus,
		})
	}

	// 链表节点指向 buf 内部，显式保活直到数据拷贝完成
	runtime.KeepAlive(buf)
	return entries, nil
}

// 匹配层级：数值越大越强。名字匹配组（前缀/精确）永远优于描述匹配组。
const (
	rankNoMatch    = 0
	rankDescHint   = 1
	rankNamePrefix = 2
	rankNameExact  = 3
)

// rankTunAdapter 计算适配器与目标 TUN 的匹配层级，rankNoMatch 表示不匹配。
// isStrongTunDescription 判断适配器描述是否属于"确定是我们自己"的强信号。
func isStrongTunDescription(description string) bool {
	desc := strings.ToLower(strings.TrimSpace(description))
	for _, hint := range tunAdapterStrongDescriptionHints {
		if strings.Contains(desc, hint) {
			return true
		}
	}
	return false
}

func rankTunAdapter(friendlyName, description, deviceName string) int {
	friendly := strings.ToLower(strings.TrimSpace(friendlyName))
	desc := strings.ToLower(strings.TrimSpace(description))
	device := strings.ToLower(strings.TrimSpace(deviceName))

	if device != "" {
		if friendly == device {
			return rankNameExact
		}
		// Wintun 适配器名可能带后缀（如配置 GOCLASHZ、实际 GOCLASHZT）
		if strings.HasPrefix(friendly, device) {
			return rankNamePrefix
		}
	}

	for _, hint := range tunAdapterDescriptionHints {
		if strings.Contains(desc, hint) {
			return rankDescHint
		}
	}

	return rankNoMatch
}

// probeTunRoutes 读取指定接口上的路由（只读快照）
func probeTunRoutes(luid uint64, ifIndex uint32) []TunRouteInfo {
	routes := make([]TunRouteInfo, 0, 8)

	for _, family := range []uint16{uint16(windows.AF_INET), uint16(windows.AF_INET6)} {
		var table *windows.MibIpForwardTable2
		if err := windows.GetIpForwardTable2(family, &table); err != nil || table == nil {
			continue
		}

		familyLabel := "ipv6"
		if family == uint16(windows.AF_INET) {
			familyLabel = "ipv4"
		}

		for _, row := range table.Rows() {
			if row.InterfaceLuid != luid && row.InterfaceIndex != ifIndex {
				continue
			}

			ip := sockaddrToIP(row.DestinationPrefix.Prefix)
			if ip == nil {
				continue
			}

			route := TunRouteInfo{
				Family:      familyLabel,
				Destination: fmt.Sprintf("%s/%d", ip.String(), row.DestinationPrefix.PrefixLength),
				Metric:      row.Metric,
			}
			if nextHop := sockaddrToIP(row.NextHop); nextHop != nil && !nextHop.IsUnspecified() {
				route.NextHop = nextHop.String()
			}
			routes = append(routes, route)
		}

		windows.FreeMibTable(unsafe.Pointer(table))
	}

	return routes
}

// sockaddrToIP 把 SOCKADDR_INET 联合体转换为 net.IP（只读，不做任何系统调用）
func sockaddrToIP(sa windows.RawSockaddrInet) net.IP {
	switch sa.Family {
	case uint16(windows.AF_INET):
		in4 := (*windows.RawSockaddrInet4)(unsafe.Pointer(&sa))
		ip := net.IPv4(in4.Addr[0], in4.Addr[1], in4.Addr[2], in4.Addr[3])
		return ip.To4()
	case uint16(windows.AF_INET6):
		in6 := (*windows.RawSockaddrInet6)(unsafe.Pointer(&sa))
		ip := make(net.IP, net.IPv6len)
		copy(ip, in6.Addr[:])
		return ip
	default:
		return nil
	}
}

// ================= Wintun 幽灵设备清理（唯一的写操作，且只针对幽灵节点） =================
//
// 内核如果在「Wintun 正在注册设备节点」的途中被结束，会留下一个 CM_PROB_PHANTOM 节点：
// 注册表 HKLM\SYSTEM\CurrentControlSet\Enum\SWD\WINTUN\{GUID} 里有，设备本体并不存在。
// 之后每次 WintunCreateAdapter 撞到它都直接返回 ERROR_FILE_NOT_FOUND，内核打印
// "configure tun interface: The system cannot find the file specified"；重装程序、
// 在设备管理器里删适配器都不会清掉它，表现为 TUN 永久起不来。
//
// 安全边界（必须守住）：
//   - 只用 cfgmgr32 的 CM_Get_DevNode_Status 判定 CM_PROB_PHANTOM，**只删幽灵节点**；
//     真实存在（哪怕是 Down）的适配器一律不碰，避免把正在工作的网卡删掉。
//   - 只认 FriendlyName 命中本程序 device 名或 "Meta Tunnel" 的节点，别的软件的 Wintun 设备不动。
//   - 单个节点 5s 超时、总量上限 8 个，避免 pnputil 卡住把重启流程一起拖死。
const (
	wintunEnumKeyPath = `SYSTEM\CurrentControlSet\Enum\SWD\WINTUN`
	// cmProbPhantom 是设备"只存在于注册表、本体不存在"的问题码（CM_PROB_PHANTOM）。
	cmProbPhantom = 24
	// cmLocateDevNodePhantom 让 CM_Locate_DevNode 能找到幽灵节点。
	cmLocateDevNodePhantom = 0x00000001
	// purgeDeviceTimeout / purgeDeviceLimit 限制清理的耗时上限。
	purgeDeviceTimeout = 5 * time.Second
	purgeDeviceLimit   = 8
)

var (
	cfgmgr32DLL            = windows.NewLazySystemDLL("cfgmgr32.dll")
	procCMLocateDevNodeW   = cfgmgr32DLL.NewProc("CM_Locate_DevNodeW")
	procCMGetDevNodeStatus = cfgmgr32DLL.NewProc("CM_Get_DevNode_Status")
)

// PurgePhantomWintunDevices 清理本程序残留的 Wintun 幽灵设备节点，返回清理成功的个数。
// 只应在「适配器确实缺失、准备重启内核」时调用。
func PurgePhantomWintunDevices(deviceName string) (int, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, wintunEnumKeyPath, registry.READ)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer key.Close()

	ids, err := key.ReadSubKeyNames(-1)
	if err != nil {
		return 0, err
	}

	removed := 0
	var firstErr error
	for _, id := range ids {
		if removed >= purgeDeviceLimit {
			break
		}
		instanceID := `SWD\WINTUN\` + id
		if !isOwnWintunDeviceName(key, id, deviceName) || !isPhantomDevice(instanceID) {
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), purgeDeviceTimeout)
		cmd := exec.CommandContext(ctx, "pnputil.exe", "/remove-device", instanceID)
		utils.HideCommandWindow(cmd, 0)
		err := cmd.Run()
		cancel()
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("移除幽灵设备 %s 失败: %w", instanceID, err)
			}
			continue
		}
		removed++
	}
	return removed, firstErr
}

// isOwnWintunDeviceName 判断一个 SWD\WINTUN 子键是不是本程序留下的设备节点（不看存在性）。
func isOwnWintunDeviceName(parent registry.Key, id, deviceName string) bool {
	sub, err := registry.OpenKey(parent, id, registry.READ)
	if err != nil {
		return false
	}
	defer sub.Close()

	friendly, _, err := sub.GetStringValue("FriendlyName")
	if err != nil {
		return false
	}
	friendly = strings.ToLower(strings.TrimSpace(friendly))
	if friendly == "" {
		return false
	}

	// 适配器名可能带后缀（如 GOCLASHZT），与 ProbeTunAdapter 的前缀匹配保持一致。
	if name := strings.ToLower(strings.TrimSpace(deviceName)); name != "" && strings.HasPrefix(friendly, name) {
		return true
	}
	for _, hint := range tunAdapterStrongDescriptionHints {
		if strings.Contains(friendly, hint) {
			return true
		}
	}
	return false
}

// isPhantomDevice 用 cfgmgr32 判定设备实例是否只是幽灵节点（CM_PROB_PHANTOM）。
// 定位失败（设备其实在、或权限不足）一律返回 false —— 宁可少删，不可错删。
func isPhantomDevice(instanceID string) bool {
	idPtr, err := windows.UTF16PtrFromString(instanceID)
	if err != nil {
		return false
	}
	var devInst uint32
	if cr, _, _ := procCMLocateDevNodeW.Call(
		uintptr(unsafe.Pointer(&devInst)),
		uintptr(unsafe.Pointer(idPtr)),
		uintptr(cmLocateDevNodePhantom),
	); cr != 0 {
		return false
	}
	var status, problem uint32
	if cr, _, _ := procCMGetDevNodeStatus.Call(
		uintptr(unsafe.Pointer(&status)),
		uintptr(unsafe.Pointer(&problem)),
		uintptr(devInst),
		0,
	); cr != 0 {
		return false
	}
	return problem == cmProbPhantom
}
