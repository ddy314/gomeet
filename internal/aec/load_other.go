//go:build (!linux && !windows) || !amd64

package aec

func load() *api { return nil }
