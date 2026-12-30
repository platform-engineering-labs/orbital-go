package tree

// machine returns the machine's processors, its memory and its system's
// version: 0 and nothing for what cannot be found.
func machine(file func(path string) (string, bool)) (cores, memory uint64, version string) {
	if list, has := file("/sys/devices/system/cpu/online"); has {
		cores, _ = CoresListed(list)
	}
	if meminfo, has := file("/proc/meminfo"); has {
		memory, _ = MeminfoTotal(meminfo)
	}
	version, _ = file("/proc/sys/kernel/osrelease")
	return cores, memory, version
}
