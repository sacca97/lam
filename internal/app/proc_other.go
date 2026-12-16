//go:build !linux && !darwin

package app

import "time"

func processArgv(int) []string { return nil }

func groupChildren(_, _ int) []int { return nil }

func processWorkingDirectory(int) string { return "" }

func processOpenFiles(int) []string { return nil }

func processTree(int) ([]int, bool) { return nil, false }

func processTreeStats(int) (time.Duration, bool, bool) { return 0, false, false }

func processChildrenLive(int, bool) (bool, bool) { return false, false }
