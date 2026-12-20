//go:build integration

package greeting

import "testing"

// TestHelloGreetsEveryName holds Hello to greeting each name it is handed, as a caller greeting a list of people does:
// the Integration tier's test, built only with its tag, which the IntegrationTests step runs and UnitTests never does.
func TestHelloGreetsEveryName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Ada", "Grace"} {
		if said, want := Hello(name), "Hello, "+name+"."; said != want {
			t.Errorf("Hello said %q, want %q", said, want)
		}
	}
}
