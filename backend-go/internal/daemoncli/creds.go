// Package daemoncli holds the on-host helpers used by cmd/daemon:
// credential file persistence and the browser-callback login flow.
package daemoncli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Credentials is the on-disk shape at ~/.config/batonboard/credentials.json.
type Credentials struct {
	ServerURL   string `json:"server_url"`
	DaemonToken string `json:"daemon_token"`
	RuntimeID   string `json:"runtime_id"`
	UserEmail   string `json:"user_email,omitempty"`
}

// Path returns the credentials.json path, honoring XDG_CONFIG_HOME and
// OPEN_TICKETS_CONFIG_DIR for testability.
func Path() (string, error) {
	if dir := os.Getenv("OPEN_TICKETS_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "credentials.json"), nil
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("home dir: %w", err)
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "batonboard", "credentials.json"), nil
}

// Load reads credentials.json. Returns (nil, nil) if the file is absent.
func Load() (*Credentials, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p, err)
	}
	var c Credentials
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	return &c, nil
}

// Save writes credentials.json with 0600 perms. Creates parent dirs.
func Save(c *Credentials) (string, error) {
	p, err := Path()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", fmt.Errorf("mkdir: %w", err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", p, err)
	}
	return p, nil
}

// Delete removes credentials.json. No-op if absent.
func Delete() (string, error) {
	p, err := Path()
	if err != nil {
		return "", err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return p, nil
}
