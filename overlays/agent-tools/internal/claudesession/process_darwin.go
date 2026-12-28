package claudesession

import (
	"time"

	"golang.org/x/sys/unix"
)

// Running is process pid as the kernel has it now, from the kern.proc.pid
// sysctl, false where no such process runs.
func Running(pid int) (Process, bool) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(k.Proc.P_pid) != pid {
		return Process{}, false
	}
	started := k.Proc.P_starttime
	return Process{Parent: int(k.Eproc.Ppid), Started: time.Unix(started.Sec, int64(started.Usec)*1000)}, true
}
