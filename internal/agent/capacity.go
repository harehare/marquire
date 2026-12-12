//go:build unix

package agent

import "syscall"

// capacity is what the agent says of its host: the bytes free where instances live (-1 if that
// cannot be read) and how many databases it takes at most (0: no limit).
func (a *Agent) capacity() (free int64, maxDatabases int) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(a.Dir, &st); err != nil {
		return -1, a.MaxDatabases
	}

	return int64(st.Bavail) * int64(st.Bsize), a.MaxDatabases //nolint:unconvert // the types differ by system
}
