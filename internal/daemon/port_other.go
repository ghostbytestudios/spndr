//go:build !windows

package daemon

func addressInUse(error) bool { return false }
