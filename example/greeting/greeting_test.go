package greeting

import "testing"

// TestHelloGreetsByName holds Hello to its one sentence.
func TestHelloGreetsByName(t *testing.T) {
	t.Parallel()
	if said := Hello("Ada"); said != "Hello, Ada." {
		t.Errorf("Hello said %q, want %q", said, "Hello, Ada.")
	}
}
