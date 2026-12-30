package target

// deviceMajor and deviceMinor decode dev_t the way glibc encodes it. The
// kernel writes the same two numbers to /proc/self/mountinfo as "major:minor".
func deviceMajor(dev uint64) uint64 {
	return (dev>>8)&0xfff | uint64(uint32(dev>>32))&^0xfff
}

func deviceMinor(dev uint64) uint64 {
	return dev&0xff | uint64(uint32(dev>>12))&^0xff
}
