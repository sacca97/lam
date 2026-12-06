//go:build !linux && !darwin

package app

import "time"

func processArgv(int) []string { return nil }

func groupChildren(_, _ int) []int { return nil }

func processWorkingDirectory(int) string { return "" }

func processTree(int) ([]int, bool) { return nil, false }

func processCPU(int) (time.Duration, bool) { return 0, false }
