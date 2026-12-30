package web

import "syscall"

func freeSpace(point string) *uint64 {
	var stat syscall.Statfs_t
	if syscall.Statfs(point, &stat) != nil {
		return nil
	}
	free := stat.Bavail * uint64(stat.Bsize)
	return &free
}
