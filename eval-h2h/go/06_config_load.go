package config

import (
	"encoding/json"
	"os"
)

type Config struct {
	Listen string `json:"listen"`
	Debug  bool   `json:"debug"`
}

func Load(path string) (*Config, error) {
	var cfg Config
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, err
		}
	}
	return &cfg, nil
}
