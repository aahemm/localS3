package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

const (
	DefaultListen      = ":9000"
	DefaultRegion      = "us-east-1"
	DefaultChunkBytes  = 8 << 20
	DefaultReplication = "000"
	DefaultPendingTTL  = 24 * time.Hour
	MaxPutObjectBytes  = 5 << 30
)

// Config is the process configuration for the PutObject server.
type Config struct {
	ListenAddr   string
	DatabaseURL  string
	WeedMaster   string
	AccessKey    string
	SecretKey    string
	Region       string
	ChunkBytes   int
	Replication  string
	UsePublicURL bool
	OwnerID      string
	PendingTTL   time.Duration
}

func FromEnv() (Config, error) {
	c := Config{
		ListenAddr:   env("LISTEN", DefaultListen),
		DatabaseURL:  os.Getenv("DATABASE_URL"),
		WeedMaster:   os.Getenv("WEED_MASTER"),
		AccessKey:    os.Getenv("ACCESS_KEY"),
		SecretKey:    os.Getenv("SECRET_KEY"),
		Region:       env("REGION", DefaultRegion),
		ChunkBytes:   DefaultChunkBytes,
		Replication:  env("REPLICATION", DefaultReplication),
		UsePublicURL: os.Getenv("WEED_USE_PUBLIC_URL") == "true",
		OwnerID:      os.Getenv("OWNER_ID"),
		PendingTTL:   DefaultPendingTTL,
	}
	if c.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}
	if c.WeedMaster == "" {
		return Config{}, fmt.Errorf("WEED_MASTER is required")
	}
	if c.AccessKey == "" || c.SecretKey == "" {
		return Config{}, fmt.Errorf("ACCESS_KEY and SECRET_KEY are required")
	}
	if v := os.Getenv("CHUNK_BYTES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return Config{}, fmt.Errorf("CHUNK_BYTES must be a positive integer")
		}
		c.ChunkBytes = n
	}
	return c, nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
