// Package config loads misskey-files-proxy configuration from a YAML file,
// with environment variables overriding individual fields.
package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Config is the full configuration for both the server and migrate commands.
type Config struct {
	// ListenAddr is the address the HTTP server binds to: either "host:port" for
	// TCP (e.g. "127.0.0.1:8081"), or "unix:/path/to.sock" for a Unix domain socket.
	ListenAddr string `yaml:"listenAddr"`

	// ListenSocketMode, if set, chmods the socket file after creation (octal string,
	// e.g. "0660"). Only meaningful when ListenAddr is a unix: socket; nginx usually
	// runs as a different user/group than this process, so the socket's default
	// permissions (governed by umask) often need loosening for it to connect.
	ListenSocketMode string `yaml:"listenSocketMode"`

	// FilesDir is Misskey's ./files directory (storedInternal files), read-only.
	FilesDir string `yaml:"filesDir"`

	// StatePath is the path to the SQLite state database tracking R2 migration progress.
	StatePath string `yaml:"statePath"`

	// Upstream, if set, is where Misskey itself listens: "host:port" for TCP, or
	// "unix:/path/to.sock" for a Unix domain socket (same convention as ListenAddr).
	// /files/:key requests this tool doesn't own (not migrated, and not a
	// storedInternal row) are reverse-proxied there instead of answered with 204/404.
	Upstream string `yaml:"upstream"`

	Postgres Postgres `yaml:"postgres"`
	R2       R2       `yaml:"r2"`
}

// Postgres holds the read-only connection info for Misskey's database.
type Postgres struct {
	DSN string `yaml:"dsn" env:"MFP_POSTGRES_DSN"`
}

// R2 holds Cloudflare R2 (S3-compatible) connection and exposure settings.
type R2 struct {
	// AccountID is the Cloudflare account id, used to build the default S3 API endpoint.
	AccountID string `yaml:"accountId" env:"MFP_R2_ACCOUNT_ID"`
	// Endpoint overrides the default R2 endpoint (useful for testing against a local S3-compatible server).
	Endpoint        string `yaml:"endpoint" env:"MFP_R2_ENDPOINT"`
	Bucket          string `yaml:"bucket" env:"MFP_R2_BUCKET"`
	AccessKeyID     string `yaml:"accessKeyId" env:"MFP_R2_ACCESS_KEY_ID"`
	SecretAccessKey string `yaml:"secretAccessKey" env:"MFP_R2_SECRET_ACCESS_KEY"`
	// KeyPrefix is prepended to every object key this tool writes, keeping it out of the
	// way of anything Misskey's own built-in object storage feature might use in the same bucket/account.
	KeyPrefix string `yaml:"keyPrefix" env:"MFP_R2_KEY_PREFIX"`
	// PublicBaseURL is the public custom-domain base URL objects are served from, e.g.
	// "https://media.example.com". Objects are exposed at "<PublicBaseURL>/<KeyPrefix><key>".
	PublicBaseURL string `yaml:"publicBaseUrl" env:"MFP_R2_PUBLIC_BASE_URL"`
}

// Load reads a YAML config file and applies environment variable overrides.
func Load(path string) (*Config, error) {
	var cfg Config
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open config: %w", err)
	}
	defer f.Close()

	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	applyEnvOverrides(&cfg)

	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:8081"
	}
	if cfg.FilesDir == "" {
		return nil, fmt.Errorf("filesDir must be set")
	}
	if cfg.StatePath == "" {
		return nil, fmt.Errorf("statePath must be set")
	}
	if cfg.Postgres.DSN == "" {
		return nil, fmt.Errorf("postgres.dsn must be set")
	}

	return &cfg, nil
}

func applyEnvOverrides(cfg *Config) {
	if v := os.Getenv("MFP_LISTEN_ADDR"); v != "" {
		cfg.ListenAddr = v
	}
	if v := os.Getenv("MFP_LISTEN_SOCKET_MODE"); v != "" {
		cfg.ListenSocketMode = v
	}
	if v := os.Getenv("MFP_FILES_DIR"); v != "" {
		cfg.FilesDir = v
	}
	if v := os.Getenv("MFP_STATE_PATH"); v != "" {
		cfg.StatePath = v
	}
	if v := os.Getenv("MFP_UPSTREAM"); v != "" {
		cfg.Upstream = v
	}
	if v := os.Getenv("MFP_POSTGRES_DSN"); v != "" {
		cfg.Postgres.DSN = v
	}
	if v := os.Getenv("MFP_R2_ACCOUNT_ID"); v != "" {
		cfg.R2.AccountID = v
	}
	if v := os.Getenv("MFP_R2_ENDPOINT"); v != "" {
		cfg.R2.Endpoint = v
	}
	if v := os.Getenv("MFP_R2_BUCKET"); v != "" {
		cfg.R2.Bucket = v
	}
	if v := os.Getenv("MFP_R2_ACCESS_KEY_ID"); v != "" {
		cfg.R2.AccessKeyID = v
	}
	if v := os.Getenv("MFP_R2_SECRET_ACCESS_KEY"); v != "" {
		cfg.R2.SecretAccessKey = v
	}
	if v := os.Getenv("MFP_R2_KEY_PREFIX"); v != "" {
		cfg.R2.KeyPrefix = v
	}
	if v := os.Getenv("MFP_R2_PUBLIC_BASE_URL"); v != "" {
		cfg.R2.PublicBaseURL = v
	}
}
