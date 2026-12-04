package app

import (
	"os"
	"strconv"
	"strings"
)

func processArgv(pid int) []string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
}

// groupChildren are the children of pid; on Linux they share its group
// unless they made their own, which a shell without job control does not.
func groupChildren(group, pid int) []int {
	kids, _ := procChildren(pid)
	return kids
}
