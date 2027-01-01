package main

import (
	"unsafe"

	"github.com/lxn/win"
)

func defaultDesktopSize() (int, int) {
	const spiGetWorkArea = 0x0030
	var area win.RECT
	if !win.SystemParametersInfo(spiGetWorkArea, 0, unsafe.Pointer(&area), 0) {
		return 1240, 720
	}
	dc := win.GetDC(0)
	if dc == 0 {
		return 1240, 720
	}
	defer win.ReleaseDC(0, dc)
	return fitDesktopSize(int(area.Right-area.Left), int(area.Bottom-area.Top), int(win.GetDeviceCaps(dc, win.LOGPIXELSX)))
}

func fitDesktopSize(width, height, dpi int) (int, int) {
	if width <= 0 || height <= 0 || dpi <= 0 {
		return 1240, 720
	}
	// Wails uses logical pixels. Leave room around the frame and exclude the taskbar.
	w, h := width*96/dpi, height*96/dpi
	return max(760, min(1624, w*95/100)), max(480, min(948, h*93/100))
}
