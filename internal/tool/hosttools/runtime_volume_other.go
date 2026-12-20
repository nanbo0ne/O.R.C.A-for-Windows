//go:build !windows

package hosttools

func localVolume(string) bool { return true }
