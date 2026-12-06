package entry

// Problem is one promise the entry broke.
type Problem struct {
	// Check is the promise broken.
	Check Check
	// Message is what was found, in words, naming the run and what it did.
	Message string
}
