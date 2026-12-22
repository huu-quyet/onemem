//go:build !windows

package main

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

// probeMachine reads the CPU model, RAM and OS version so a recorded number is
// attributable to hardware. Best effort: an unknown field is recorded as such
// instead of failing the run.
func probeMachine() machineInfo {
	info := machineInfo{Cores: runtime.NumCPU(), CPU: "unknown"}
	switch runtime.GOOS {
	case "linux":
		if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "model name") {
					if _, value, ok := strings.Cut(line, ":"); ok {
						info.CPU = strings.TrimSpace(value)
					}
					break
				}
			}
		}
		if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "MemTotal:") {
					fields := strings.Fields(line)
					if len(fields) >= 2 {
						if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
							info.RAMBytes = kb * 1024
						}
					}
				}
			}
		}
		if raw, err := os.ReadFile("/etc/os-release"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "PRETTY_NAME=") {
					info.OSVersion = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
				}
			}
		}
	case "darwin":
		if out, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
			info.CPU = strings.TrimSpace(string(out))
		}
		if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
			if ram, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64); err == nil {
				info.RAMBytes = ram
			}
		}
		if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
			info.OSVersion = "macOS " + strings.TrimSpace(string(out))
		}
	}
	return info
}
