// Package config reads the process configuration from the environment. .env.example lists every
// variable; the platform client ids are read by platform.Load.
package config

import (
	"encoding/base64"
	"errors"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Addr, DataDir, BaseURL   string
	SignupCode               string  // empty: signup is off, owners only come from `adduser`
	OwnerCapUSD              float64 // most one owner can spend in any 24 hours, across all their accounts
	DefaultLLM, DefaultVideo string

	// Key is APP_KEY, decoded. It encrypts OAuth tokens and signs media links; only serve needs it.
	Key []byte

	OpenRouterURL, OpenRouterKey                   string
	HiggsfieldURL, HiggsfieldKey, HiggsfieldSecret string
}

func Load() (Config, error) {
	key, err := base64.StdEncoding.DecodeString(os.Getenv("APP_KEY"))
	if err != nil {
		key = nil
	}
	capUSD, err := strconv.ParseFloat(env("OWNER_DAILY_CAP_USD", "20"), 64)
	if err != nil || capUSD < 0 {
		return Config{}, errors.New("OWNER_DAILY_CAP_USD must be a number of dollars, 0 or more")
	}
	return Config{
		Addr:             env("ADDR", ":8080"),
		DataDir:          env("DATA_DIR", "data"),
		BaseURL:          strings.TrimRight(env("BASE_URL", "http://localhost:8080"), "/"),
		SignupCode:       os.Getenv("SIGNUP_CODE"),
		OwnerCapUSD:      capUSD,
		DefaultLLM:       env("DEFAULT_LLM_MODEL", "anthropic/claude-sonnet-5.5"),
		DefaultVideo:     env("DEFAULT_VIDEO_MODEL", "kling-video/v3.0/pro/text-to-video"),
		Key:              key,
		OpenRouterURL:    env("OPENROUTER_URL", "https://openrouter.ai/api/v1"),
		OpenRouterKey:    os.Getenv("OPENROUTER_API_KEY"),
		HiggsfieldURL:    env("HIGGSFIELD_URL", "https://api.higgsfield.ai"),
		HiggsfieldKey:    os.Getenv("HIGGSFIELD_KEY"),
		HiggsfieldSecret: os.Getenv("HIGGSFIELD_SECRET"),
	}, nil
}

// CheckServe reports the first setting `serve` can't run without.
func (c Config) CheckServe() error {
	if len(c.Key) != 32 {
		return errors.New("APP_KEY must be 32 random bytes, base64 (openssl rand -base64 32); it encrypts OAuth tokens, keep it safe")
	}
	if c.OpenRouterKey == "" || c.HiggsfieldKey == "" || c.HiggsfieldSecret == "" {
		return errors.New("OPENROUTER_API_KEY, HIGGSFIELD_KEY and HIGGSFIELD_SECRET are required")
	}
	return nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
