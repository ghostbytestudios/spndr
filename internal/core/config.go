package core

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"strings"
)

type CustomProvider struct {
	BaseURL          string  `json:"baseUrl"`
	InputPerMillion  float64 `json:"inputPerMillion"`
	OutputPerMillion float64 `json:"outputPerMillion"`
}

type SwitchyardConfig struct {
	Enabled       bool `json:"enabled"`
	CodeNodes     bool `json:"codeNodes"`
	PrivateHosts  bool `json:"privateHosts"`
	RetentionDays int  `json:"retentionDays"`
}

type Config struct {
	Version    int              `json:"version"`
	Port       int              `json:"port"`
	Host       string           `json:"host"`
	Custom     *CustomProvider  `json:"custom,omitempty"`
	Switchyard SwitchyardConfig `json:"switchyard"`
}

func DefaultConfig() Config {
	return Config{
		Version:    1,
		Port:       DefaultPort,
		Host:       DefaultHost,
		Switchyard: SwitchyardConfig{Enabled: true, RetentionDays: 30},
	}
}

func (c Config) Validate() error {
	switch {
	case c.Version != 1:
		return errors.New("version must be 1")
	case c.Port < 1 || c.Port > 65535:
		return errors.New("port must be between 1 and 65535")
	case c.Host != DefaultHost:
		return errors.New("Spndr only binds to 127.0.0.1")
	case c.Switchyard.RetentionDays < 0 || c.Switchyard.RetentionDays > 3650:
		return errors.New("retentionDays must be between 0 and 3650")
	}
	if c.Custom != nil {
		return c.Custom.Validate()
	}
	return nil
}

func (c *CustomProvider) Validate() error {
	parsed, err := url.Parse(c.BaseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return Errorf("bad_request", "The base URL must start with http:// or https://.")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return Errorf("bad_request", "The base URL cannot hold a user name, a query, or a fragment.")
	}
	for _, rate := range []float64{c.InputPerMillion, c.OutputPerMillion} {
		if !(rate >= 0 && rate <= 100_000) {
			return Errorf("bad_request", "A price per million tokens must be between 0 and 100000.")
		}
	}
	return nil
}

func (c *CustomProvider) Root() string {
	return strings.TrimSuffix(strings.TrimRight(c.BaseURL, "/"), "/v1")
}

func EnsureConfig(home string) (Config, error) {
	if err := EnsureHome(home); err != nil {
		return Config{}, err
	}
	if _, err := os.Stat(ConfigFile(home)); errors.Is(err, fs.ErrNotExist) {
		config := DefaultConfig()
		return config, WriteConfig(home, config)
	}
	return ReadConfig(home)
}

func ReadConfig(home string) (Config, error) {
	file := ConfigFile(home)
	raw, err := os.ReadFile(file)
	if err != nil {
		return Config{}, Errorf("config", "Could not read %s: %v", file, err)
	}
	config := DefaultConfig()
	if err := json.Unmarshal(raw, &config); err != nil {
		return Config{}, Errorf("config", "Could not read %s: %v", file, err)
	}
	if err := config.Validate(); err != nil {
		return Config{}, Errorf("config", "Config %s is invalid: %v", file, err)
	}
	return config, nil
}

func WriteConfig(home string, config Config) error {
	if err := config.Validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	return WritePrivate(ConfigFile(home), append(raw, '\n'))
}
