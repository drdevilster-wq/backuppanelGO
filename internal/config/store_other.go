//go:build !linux

package config

func readPrivate(string) ([]byte, error)           { return nil, ErrUnsupported }
func publish(string, []byte, []byte) (bool, error) { return false, ErrUnsupported }
