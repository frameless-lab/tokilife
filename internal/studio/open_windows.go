//go:build windows

package studio

import (
	"os/exec"
	"strings"
)

func isUNCPath(p string) bool {
	return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//")
}

func openDirectoryInOS(target string) error {
	return exec.Command("explorer.exe", target).Start()
}
