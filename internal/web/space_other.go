//go:build !linux

package web

func freeSpace(string) *uint64 { return nil }
