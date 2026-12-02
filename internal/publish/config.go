package publish

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
)

const minRevalidateSecret = 32

type Config struct {
	AccountID        string
	AccessKeyID      string
	SecretAccessKey  string
	Bucket           string
	Endpoint         string
	PublicURL        string
	RevalidateURL    string
	RevalidateSecret string
}

func ConfigFromEnv() (Config, error) {
	cfg := Config{
		AccountID:        strings.TrimSpace(os.Getenv("R2_ACCOUNT_ID")),
		AccessKeyID:      strings.TrimSpace(os.Getenv("R2_ACCESS_KEY_ID")),
		SecretAccessKey:  strings.TrimSpace(os.Getenv("R2_SECRET_ACCESS_KEY")),
		Bucket:           strings.TrimSpace(os.Getenv("R2_BUCKET")),
		Endpoint:         strings.TrimSpace(os.Getenv("R2_ENDPOINT")),
		PublicURL:        strings.TrimSpace(os.Getenv("FOLIO_PUBLIC_URL")),
		RevalidateURL:    strings.TrimSpace(os.Getenv("FOLIO_REVALIDATE_URL")),
		RevalidateSecret: os.Getenv("FOLIO_REVALIDATE_SECRET"),
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	if cfg.Endpoint != "" {
		if err := validURL("R2_ENDPOINT", cfg.Endpoint); err != nil {
			return Config{}, err
		}
	}
	if cfg.RevalidateURL != "" {
		if err := validURL("FOLIO_REVALIDATE_URL", cfg.RevalidateURL); err != nil {
			return Config{}, err
		}
	}
	if cfg.RevalidateSecret != "" && len(cfg.RevalidateSecret) < minRevalidateSecret {
		return Config{}, fmt.Errorf("FOLIO_REVALIDATE_SECRET must be at least %d characters", minRevalidateSecret)
	}
	return cfg, nil
}

func (c Config) Missing() []string {
	var missing []string
	for name, value := range map[string]string{
		"R2_ACCOUNT_ID":        c.AccountID,
		"R2_ACCESS_KEY_ID":     c.AccessKeyID,
		"R2_SECRET_ACCESS_KEY": c.SecretAccessKey,
		"R2_BUCKET":            c.Bucket,
	} {
		if value == "" {
			missing = append(missing, name)
		}
	}
	if validURL("FOLIO_PUBLIC_URL", c.PublicURL) != nil {
		missing = append(missing, "FOLIO_PUBLIC_URL")
	}
	slices.Sort(missing)
	return missing
}

func (c Config) Enabled() bool {
	return len(c.Missing()) == 0
}

func (c Config) Revalidates() bool {
	return c.RevalidateURL != "" && c.RevalidateSecret != ""
}

func (c Config) endpoint() string {
	if c.Endpoint != "" {
		return c.Endpoint
	}
	return "https://" + c.AccountID + ".r2.cloudflarestorage.com"
}

func validURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New(name + " must be an absolute http(s) URL")
	}
	return nil
}
