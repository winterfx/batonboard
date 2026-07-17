package daemonrt

import "testing"

func TestAcquireSingleton(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	release, err := acquireSingleton("https://srv.example", "rt-1")
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}

	// A second acquire for the same (server, runtime) must be refused while
	// the first holds the lock.
	if _, err := acquireSingleton("https://srv.example", "rt-1"); err == nil {
		t.Fatal("second acquire succeeded; want refusal while lock held")
	}

	// A different (server, runtime) gets its own lock and is allowed.
	otherRelease, err := acquireSingleton("https://other.example", "rt-1")
	if err != nil {
		t.Fatalf("acquire for different server: %v", err)
	}
	otherRelease()

	// After release, the original key can be acquired again.
	release()
	again, err := acquireSingleton("https://srv.example", "rt-1")
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	again()
}
