//go:build !windows

package main

import "errors"

func qaPlatformEnvironment(string) (map[string]string, error) {
	return nil, errors.New("portable QA requires Windows")
}

func qaPlainFile(string) bool { return false }
