package performance

import "syscall"

// runningSysctl reads one of the running Mac's sysctl values raw, through the standard library, which trims one zero
// byte that ends it, as decodeLoadAverage reads.
func runningSysctl(name string) ([]byte, error) {
	value, failure := syscall.Sysctl(name)
	if failure != nil {
		return nil, failure
	}
	return []byte(value), nil
}
