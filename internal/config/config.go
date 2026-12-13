package config

import (
	"fmt"
	"os"
	"time"
)

const (
	DefaultListen     = ":9000"
	DefaultRegion     = "us-east-1"
	DefaultDataDir    = "./data"
	DefaultOrphanTTL  = 24 * time.Hour
	DefaultSweepEvery = time.Minute
	MaxPutObjectBytes = 5 << 30
)

// Config is the process configuration for the LocalS3 server.
type Config struct {
	ListenAddr string
	DataDir    string
	AccessKey  string
	SecretKey  string
	Region     string
	OwnerID    string
	OrphanTTL  time.Duration
}

func FromEnv() (Config, error) {
	c := Config{
		ListenAddr: env("LISTEN", DefaultListen),
		DataDir:    env("DATA_DIR", DefaultDataDir),
		AccessKey:  os.Getenv("ACCESS_KEY"),
		SecretKey:  os.Getenv("SECRET_KEY"),
		Region:     env("REGION", DefaultRegion),
		OwnerID:    os.Getenv("OWNER_ID"),
		OrphanTTL:  DefaultOrphanTTL,
	}
	if c.AccessKey == "" || c.SecretKey == "" {
		return Config{}, fmt.Errorf("ACCESS_KEY and SECRET_KEY are required")
	}
	return c, nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
