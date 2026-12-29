package config

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Config holds per-pod local settings. Secrets (nsec, LND macaroons) never live here.
type Config struct {
	Relays          []string `json:"relays"`
	DataDir         string   `json:"data_dir"`
	ListenAddr      string   `json:"listen_addr"`
	LocalAPIAddr    string   `json:"local_api_addr"`
	LNDEndpoint     string   `json:"lnd_endpoint"`
	LNDTLSCertPath  string   `json:"lnd_tls_cert_path"`
	LNDMacaroonPath string   `json:"lnd_macaroon_path"`
	MaxPerJobSats   int64    `json:"max_per_job_sats"`
	MaxPerHourSats  int64    `json:"max_per_hour_sats"`
	MaxPerDaySats   int64    `json:"max_per_day_sats"`
}

func Default(dataDir string) Config {
	return Config{
		Relays:          []string{"ws://127.0.0.1:7777"},
		DataDir:         dataDir,
		ListenAddr:      "0.0.0.0:8090",
		LocalAPIAddr:    "127.0.0.1:8091",
		LNDEndpoint:     "127.0.0.1:10009",
		LNDTLSCertPath:  filepath.Join(dataDir, "lnd", "tls.cert"),
		LNDMacaroonPath: filepath.Join(dataDir, "lnd", "kuberbolt.macaroon"),
		MaxPerJobSats:   500,
		MaxPerHourSats:  2000,
		MaxPerDaySats:   10000,
	}
}

func Load(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func Save(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}
