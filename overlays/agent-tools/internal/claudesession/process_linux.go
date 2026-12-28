package claudesession

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Running is process pid as the kernel has it now, false where no such
// process runs. Its start is to the second, rounded down: /proc gives it
// in ticks since a boot time it gives in whole seconds.
func Running(pid int) (Process, bool) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return Process{}, false
	}
	// The fields follow the command's name, which is in parentheses and
	// may itself hold spaces and parentheses: the state, the parent, and
	// as the twentieth of them the start (proc_pid_stat(5), fields 3, 4
	// and 22).
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 20 {
		return Process{}, false
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return Process{}, false
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return Process{}, false
	}
	boot, ok := bootTime()
	if !ok {
		return Process{}, false
	}
	// The kernel reports ticks to user space at 100 a second (USER_HZ) on
	// every architecture Go builds for.
	return Process{Parent: parent, Started: boot.Add(time.Duration(ticks) * (time.Second / 100))}, true
}

// bootTime is when the system booted, the btime line of /proc/stat.
func bootTime() (time.Time, bool) {
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, false
	}
	for line := range strings.Lines(string(stat)) {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			return time.Unix(seconds, 0), err == nil
		}
	}
	return time.Time{}, false
}
