//go:build windows

package sys

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestSelectNewWintunAdapter(t *testing.T) {
	up := uint32(windows.IfOperStatusUp)
	down := uint32(windows.IfOperStatusDown)

	baseline := map[uint64]struct{}{
		0x100: {}, // 启动前就存在的 Meta Tunnel（常驻卡）
		0x101: {}, // 启动前就存在的无关网卡
	}

	addrs := []adapterEntry{
		{friendlyName: "GOCLASHZ", description: "Meta Tunnel", ifIndex: 39, luid: 0x100, operStatus: up},
		{friendlyName: "以太网", description: "Realtek PCIe GbE Family Controller", ifIndex: 8, luid: 0x101, operStatus: up},
	}

	cases := []struct {
		name     string
		addrs    []adapterEntry
		wantLuid uint64
		wantOK   bool
	}{
		{
			name:   "没有新出现的适配器：不认（交给强信号判据处理）",
			addrs:  addrs,
			wantOK: false,
		},
		{
			name: "mips 新建的 Wintun Userspace Tunnel：认",
			addrs: append(addrs, adapterEntry{
				friendlyName: "本地连接", description: "Wintun Userspace Tunnel", ifIndex: 2, luid: 0x200, operStatus: up,
			}),
			wantLuid: 0x200,
			wantOK:   true,
		},
		{
			name: "启动后新出现的非 Wintun 网卡：不认",
			addrs: append(addrs, adapterEntry{
				friendlyName: "TAP-Windows Adapter V9", description: "TAP-Windows Adapter V9", ifIndex: 12, luid: 0x300, operStatus: up,
			}),
			wantOK: false,
		},
		{
			name: "多块新卡时优先 Up 的那块",
			addrs: append(addrs,
				adapterEntry{friendlyName: "本地连接 2", description: "Wintun Userspace Tunnel", ifIndex: 3, luid: 0x400, operStatus: down},
				adapterEntry{friendlyName: "本地连接 3", description: "Wintun Userspace Tunnel", ifIndex: 4, luid: 0x401, operStatus: up},
			),
			wantLuid: 0x401,
			wantOK:   true,
		},
	}

	for _, tc := range cases {
		got, ok := selectNewWintunAdapter(tc.addrs, baseline)
		if ok != tc.wantOK {
			t.Fatalf("%s: ok=%v, want %v", tc.name, ok, tc.wantOK)
		}
		if ok && got.Luid != tc.wantLuid {
			t.Fatalf("%s: luid=%#x, want %#x", tc.name, got.Luid, tc.wantLuid)
		}
	}
}
