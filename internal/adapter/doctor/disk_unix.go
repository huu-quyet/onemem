//go:build !windows

package doctor

import (
	"fmt"
	"syscall"
)

func diskCheck(dir string) Check {
	if dir == "" {
		dir = "."
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return Check{Name: "disk", Status: StatusWarn, Detail: "cannot stat " + dir}
	}
	if st.Blocks == 0 {
		return Check{Name: "disk", Status: StatusWarn, Detail: "no blocks"}
	}
	free := float64(st.Bavail) / float64(st.Blocks) * 100
	if free < 20 {
		return Check{Name: "disk", Status: StatusFail, Detail: fmt.Sprintf("%.1f%% free, need 20%%", free)}
	}
	return Check{Name: "disk", Status: StatusOK, Detail: fmt.Sprintf("%.1f%% free", free)}
}
