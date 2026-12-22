//go:build windows

package doctor

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	getDiskFreeSpaceExW = kernel32.NewProc("GetDiskFreeSpaceExW")
)

func diskCheck(dir string) Check {
	if dir == "" {
		dir = "."
	}
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return Check{Name: "disk", Status: StatusWarn, Detail: "bad path"}
	}
	var freeAvail, total, freeTotal uint64
	r, _, _ := getDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&freeTotal)),
	)
	if r == 0 || total == 0 {
		return Check{Name: "disk", Status: StatusWarn, Detail: "cannot stat " + dir}
	}
	pct := float64(freeAvail) / float64(total) * 100
	if pct < 20 {
		return Check{Name: "disk", Status: StatusFail, Detail: fmt.Sprintf("%.1f%% free, need 20%%", pct)}
	}
	return Check{Name: "disk", Status: StatusOK, Detail: fmt.Sprintf("%.1f%% free", pct)}
}
