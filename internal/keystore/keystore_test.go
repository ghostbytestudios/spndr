package keystore

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/ghostbytestudios/spndr/internal/core"
)

func TestTestKeystoreWritesAPrivateFile(t *testing.T) {
	t.Setenv("SPNDR_KEYSTORE", "memory")
	home := t.TempDir()
	store, err := New(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("openai", "sk-test-memory-key"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(core.KeystoreFile(home))
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("got %v %v", info, err)
	}
	keys, err := List(store, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		switch key.Provider {
		case core.OpenAI:
			if !key.Set || key.Hint == nil || *key.Hint != "-key" {
				t.Fatalf("got %+v", key)
			}
		case core.Ollama:
			if key.Required || key.Set || key.Hint != nil {
				t.Fatalf("got %+v", key)
			}
		case core.Custom:
			if key.Configured {
				t.Fatalf("got %+v", key)
			}
		}
	}
	removed, err := store.Delete("openai")
	if err != nil || !removed {
		t.Fatalf("got %v %v", removed, err)
	}
}

func TestKeychainNeverReadsThePlaintextFile(t *testing.T) {
	keyring.MockInit()
	home := t.TempDir()
	if err := os.WriteFile(core.KeystoreFile(home), []byte(`{"keys":{"openai":"sk-from-the-plaintext-file"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"", "keychain"} {
		t.Setenv("SPNDR_KEYSTORE", mode)
		store, err := New(home)
		if err != nil {
			t.Fatal(err)
		}
		if value, err := store.Get("openai"); err != nil || value != "" {
			t.Fatalf("got %q %v", value, err)
		}
		if err := store.Set("anthropic", "sk-ant-abcdefgh"); err != nil {
			t.Fatal(err)
		}
		if value, _ := keyring.Get("spndr", "anthropic"); value != "sk-ant-abcdefgh" {
			t.Fatalf("the keychain entry has another name: %q", value)
		}
		if removed, err := store.Delete("anthropic"); err != nil || !removed {
			t.Fatalf("got %v %v", removed, err)
		}
		if removed, err := store.Delete("anthropic"); err != nil || removed {
			t.Fatalf("got %v %v", removed, err)
		}
	}
	t.Setenv("SPNDR_KEYSTORE", "file")
	if _, err := New(home); core.CodeOf(err) != "keystore" {
		t.Fatalf("got %v", err)
	}
}

func TestValidateProviderKey(t *testing.T) {
	for _, bad := range []string{"short", strings.Repeat("a", 501), "spndr_abcdefgh", "sk-abc\ndefgh"} {
		if _, err := ValidateProviderKey(bad); core.CodeOf(err) != "invalid_key" {
			t.Fatalf("%q: got %v", bad, err)
		}
	}
	if key, err := ValidateProviderKey("  sk-abcdefgh \n"); err != nil || key != "sk-abcdefgh" {
		t.Fatalf("got %q %v", key, err)
	}
}
