//go:build !linux && !darwin

package app

func processArgv(pid int) []string { return nil }

func groupChildren(group, pid int) []int { return nil }
