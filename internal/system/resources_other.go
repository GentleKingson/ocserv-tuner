//go:build !linux

package system

func ResourceSnapshot() Path { return Path{} }

func CPUSnapshot() (uint64, uint64, bool) { return 0, 0, false }
