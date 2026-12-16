package launcher

// Problem is one promise the launch broke.
type Problem struct {
	// Check is the promise broken.
	Check Check
	// Message is what was found, in words, naming the run and what it did.
	Message string
}
