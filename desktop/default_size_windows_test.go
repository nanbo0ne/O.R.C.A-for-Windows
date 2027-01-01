package main

import "testing"

func TestDefaultDesktopSize(t *testing.T) {
	for _, tc := range []struct{ w, h, dpi, wantW, wantH int }{
		{2560, 1528, 144, 1620, 946},
		{3840, 2064, 192, 1624, 948},
		{1920, 1032, 144, 1216, 639},
		{1366, 728, 96, 1297, 677},
		{0, 0, 0, 1240, 720},
	} {
		if w, h := fitDesktopSize(tc.w, tc.h, tc.dpi); w != tc.wantW || h != tc.wantH {
			t.Errorf("%+v: got %d x %d", tc, w, h)
		}
	}
}
