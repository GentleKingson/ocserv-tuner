//go:build !linux

package system

func ResourceSnapshot() Path { return Path{} }
