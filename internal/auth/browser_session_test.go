package auth

import (
	"path/filepath"
	"testing"

	"github.com/Mag1cFall/Gemini-Web2API/internal/gemini"
)

func TestReplaceBrowserSessionPreservesSettingsAndRejectsOldWrites(t *testing.T) {
	metadata := Metadata{
		ID: "test-gmail-com", Proxy: "socks5://127.0.0.1:21003", Disabled: true,
		AuthUser: 2, Chrome: gemini.PickChromeVersion(), Language: "en-US", PairingRenewal: "digest",
	}
	path := filepath.Join(t.TempDir(), "storage-state.json")
	previous := []StateCookie{{Name: "SID", Value: "old", Domain: ".google.com", Path: "/"}}
	file, err := New(path, StorageState{Metadata: metadata, Cookies: previous})
	if err != nil {
		t.Fatal(err)
	}
	stale := file.Account().Source
	current := []StateCookie{{Name: "SID", Value: "new", Domain: ".google.com", Path: "/"}}
	if err := file.ReplaceBrowserSession(current); err != nil {
		t.Fatal(err)
	}
	if err := stale.Save(stale.Cookies); err != nil {
		t.Fatal(err)
	}
	reopened, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	metadata.AuthUser = 0
	if got := reopened.Metadata(); got != metadata {
		t.Fatalf("metadata after re-login = %+v, want %+v", got, metadata)
	}
	if got := reopened.Account().Source.Cookies; len(got) != 1 || got[0].Value != "new" {
		t.Fatal("previous client overwrote the new session")
	}
}
