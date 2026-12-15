//go:build !unix

package pool

// SetNiceness does nothing where there is no niceness to set.
func SetNiceness(int) error {
	return nil
}
