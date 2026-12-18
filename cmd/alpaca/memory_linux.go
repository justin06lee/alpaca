package main

import "golang.org/x/sys/unix"

// machineMemory is this machine's RAM in bytes, or 0 when it cannot tell.
func machineMemory() int64 {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0
	}
	return int64(info.Totalram) * int64(info.Unit)
}
