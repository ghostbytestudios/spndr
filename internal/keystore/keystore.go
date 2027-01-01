package keystore

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"

	"github.com/ghostbytestudios/spndr/internal/core"
)

type KeyStatus struct {
	Provider   core.Provider `json:"provider"`
	Required   bool          `json:"required"`
	Set        bool          `json:"set"`
	Hint       *string       `json:"hint"`
	Label      string        `json:"label"`
	Configured bool          `json:"configured"`
}

type Store interface {
	Get(account string) (string, error)
	Set(account, secret string) error
	Delete(account string) (bool, error)
	Backend() string
}

func New(home string) (Store, error) {
	switch value := strings.TrimSpace(os.Getenv("SPNDR_KEYSTORE")); value {
	case "", "keychain":
		return keychain{}, nil
	case "memory":
		return &file{home: home}, nil
	default:
		return nil, core.Errorf("keystore", "Unknown SPNDR_KEYSTORE value %q. Use \"memory\" for tests, or leave it unset to use the OS keychain.", value)
	}
}

func ValidateProviderKey(secret string) (string, error) {
	secret = strings.TrimSpace(secret)
	if len(secret) < 8 || len(secret) > 500 {
		return "", core.Errorf("invalid_key", "A provider key should be between 8 and 500 characters.")
	}
	if strings.ContainsAny(secret, "\r\n\x00") {
		return "", core.Errorf("invalid_key", "A provider key is one line of text.")
	}
	if strings.HasPrefix(secret, core.TokenPrefix) {
		return "", core.Errorf("invalid_key", "That looks like a Spndr app token, not a provider key. Provider keys go in the keychain; apps get spndr_ tokens.")
	}
	return secret, nil
}

func List(store Store, custom bool) ([]KeyStatus, error) {
	out := make([]KeyStatus, 0, len(core.Providers))
	for _, info := range core.Providers {
		status := KeyStatus{Provider: info.ID, Label: info.Label, Required: info.Auth != core.AuthNone && info.Auth != core.AuthOptional, Configured: true}
		if info.ID == core.Custom {
			status.Configured = custom
		}
		if info.Auth != core.AuthNone {
			secret, err := store.Get(string(info.ID))
			if err != nil {
				return nil, err
			}
			if secret != "" {
				hint := secret[max(0, len(secret)-4):]
				status.Set, status.Hint = true, &hint
			}
		}
		out = append(out, status)
	}
	return out, nil
}

type keychain struct{}

func (keychain) Backend() string { return "keychain" }

func (keychain) Get(account string) (string, error) {
	secret, err := keyring.Get(core.KeychainService, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return legacyGet(account), nil
	}
	if err != nil {
		return "", failure("read", account, err)
	}
	return secret, nil
}

func (keychain) Set(account, secret string) error {
	if err := keyring.Set(core.KeychainService, account, secret); err != nil {
		return failure("store", account, err)
	}
	return nil
}

func (keychain) Delete(account string) (bool, error) {
	legacy := legacyDelete(account)
	err := keyring.Delete(core.KeychainService, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return legacy, nil
	}
	if err != nil {
		return false, failure("delete", account, err)
	}
	return true, nil
}

func failure(action, account string, err error) error {
	return core.Errorf("keychain", "Could not %s the %s key in the OS keychain (%s). Spndr will not copy it onto disk.",
		action, account, core.Redact(err.Error()))
}

const fileWarning = "TEST ONLY. Spndr writes this file only when SPNDR_KEYSTORE=memory. Production uses the OS keychain and never stores provider keys on disk."

type file struct {
	home string
	mu   sync.Mutex
}

type fileData struct {
	Warning string            `json:"warning"`
	Keys    map[string]string `json:"keys"`
}

func (f *file) Backend() string { return "memory" }

func (f *file) read() (fileData, error) {
	data := fileData{Warning: fileWarning, Keys: map[string]string{}}
	path := core.KeystoreFile(f.home)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return data, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &data)
	}
	if err != nil {
		return data, core.Errorf("keystore", "The test keystore at %s is unreadable. It is only used when SPNDR_KEYSTORE=memory.", path)
	}
	if data.Keys == nil {
		data.Keys = map[string]string{}
	}
	return data, nil
}

func (f *file) write(data fileData) error {
	data.Warning = fileWarning
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	return core.WritePrivate(core.KeystoreFile(f.home), append(raw, '\n'))
}

func (f *file) Get(account string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := f.read()
	return data.Keys[account], err
}

func (f *file) Set(account, secret string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := f.read()
	if err != nil {
		return err
	}
	data.Keys[account] = secret
	return f.write(data)
}

func (f *file) Delete(account string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := f.read()
	if err != nil {
		return false, err
	}
	if _, ok := data.Keys[account]; !ok {
		return false, nil
	}
	delete(data.Keys, account)
	return true, f.write(data)
}

type memory struct {
	mu   sync.Mutex
	keys map[string]string
}

func NewMemory(keys map[string]string) Store {
	copied := map[string]string{}
	for account, secret := range keys {
		copied[account] = secret
	}
	return &memory{keys: copied}
}

func (m *memory) Backend() string { return "memory" }

func (m *memory) Get(account string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keys[account], nil
}

func (m *memory) Set(account, secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys[account] = secret
	return nil
}

func (m *memory) Delete(account string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, found := m.keys[account]
	delete(m.keys, account)
	return found, nil
}
