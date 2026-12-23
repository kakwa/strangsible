package auth

import (
	"strings"
	"sync"
	"testing"
)

func TestWorkerTokens(t *testing.T) {
	w := NewWorkerTokens()

	home, err := w.Token("home")
	if err != nil {
		t.Fatalf("Token(home): %v", err)
	}
	if !strings.HasPrefix(home.Raw, workerTokenPrefix) {
		t.Errorf("raw token %q does not carry the %q prefix", home.Raw, workerTokenPrefix)
	}
	if home.Owner != WorkerTokenOwner || home.Project != "home" {
		t.Errorf("token = %+v, want owner %q project home", home, WorkerTokenOwner)
	}

	// A second ask for the same project reuses the registered token, so a
	// restarted worker keeps working against the same registry entry.
	again, err := w.Token("home")
	if err != nil {
		t.Fatalf("Token(home) again: %v", err)
	}
	if again.Raw != home.Raw {
		t.Errorf("token rotated within one server life: %q != %q", again.Raw, home.Raw)
	}

	edge, err := w.Token("edge")
	if err != nil {
		t.Fatalf("Token(edge): %v", err)
	}
	if edge.Raw == home.Raw {
		t.Error("two projects share one token")
	}

	got, ok := w.Lookup(home.Raw)
	if !ok || got.Project != "home" {
		t.Errorf("Lookup(home token) = %+v, %v", got, ok)
	}
	if _, ok := w.Lookup("stw_nope"); ok {
		t.Error("Lookup accepted an unregistered token")
	}
	if _, ok := w.Lookup(home.Raw[:len(home.Raw)-1]); ok {
		t.Error("Lookup accepted a truncated token")
	}

	// Concurrent lookups must not race the registry.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := w.Token("home"); err != nil {
				t.Error(err)
			}
			if _, ok := w.Lookup(edge.Raw); !ok {
				t.Error("Lookup missed a registered token")
			}
		}()
	}
	wg.Wait()
}
