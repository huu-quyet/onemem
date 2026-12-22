//go:build windows

package main

import (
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
	script := `$cpu=(Get-CimInstance Win32_Processor).Name; ` +
		`$ram=(Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory; ` +
		`$os=(Get-CimInstance Win32_OperatingSystem).Caption + ' ' + (Get-CimInstance Win32_OperatingSystem).Version; ` +
		`Write-Output "$cpu|$ram|$os"`
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		return info
	}
	parts := strings.Split(strings.TrimSpace(string(out)), "|")
	if len(parts) != 3 {
		return info
	}
	if cpu := strings.TrimSpace(parts[0]); cpu != "" {
		info.CPU = cpu
	}
	if ram, err := strconv.ParseUint(strings.TrimSpace(parts[1]), 10, 64); err == nil {
		info.RAMBytes = ram
	}
	info.OSVersion = strings.TrimSpace(parts[2])
	return info
}
