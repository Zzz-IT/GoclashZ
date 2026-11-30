//go:build windows

package sys

import "testing"

func TestClampToScreen(t *testing.T) {
	screen := WindowRect{X: 0, Y: 0, Width: 1920, Height: 1080}

	cases := []struct {
		name string
		in   WindowRect
		want WindowRect
	}{
		{
			name: "完全在屏幕内：原样保留",
			in:   WindowRect{X: 100, Y: 80, Width: 1024, Height: 768},
			want: WindowRect{X: 100, Y: 80, Width: 1024, Height: 768},
		},
		{
			name: "副屏坐标但左侧仍可见：不搬动",
			in:   WindowRect{X: -200, Y: 40, Width: 1024, Height: 768},
			want: WindowRect{X: -200, Y: 40, Width: 1024, Height: 768},
		},
		{
			name: "整块落在屏幕右侧外（拔掉副屏）：居中",
			in:   WindowRect{X: 3000, Y: 100, Width: 1024, Height: 768},
			want: WindowRect{X: 448, Y: 100, Width: 1024, Height: 768},
		},
		{
			name: "尺寸超过当前屏幕：先夹尺寸再居中",
			in:   WindowRect{X: 0, Y: 0, Width: 2560, Height: 1440},
			want: WindowRect{X: 0, Y: 0, Width: 1920, Height: 1080},
		},
		{
			name: "屏幕信息无效（GetSystemMetrics 失败）：原样返回",
			in:   WindowRect{X: 10, Y: 10, Width: 800, Height: 600},
			want: WindowRect{X: 10, Y: 10, Width: 800, Height: 600},
		},
	}

	for _, tc := range cases {
		got := clampToScreen(tc.in, screen)
		if got != tc.want {
			t.Fatalf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}

	if got := clampToScreen(WindowRect{X: 5, Y: 5, Width: 800, Height: 600}, WindowRect{}); got.Width != 800 {
		t.Fatalf("无效屏幕信息时不应改动矩形, got %+v", got)
	}
}
