// Package config provides configuration for the Audit Service.
package config

import (
	"time"

	"github.com/ggid/ggid/pkg/httputil"
	"github.com/ggid/ggid/services/audit/internal/consumer"
	"github.com/ggid/ggid/services/audit/internal/data"
)

// Config holds all configuration for the Audit Service.
type Config struct {
	GRPCAddr        string
	HTTPAddr        string
	DB              data.Config
	NATS            consumer.Config
	HashChainSecret string
}

func FromEnv() *Config {
	return &Config{
		GRPCAddr: getEnv("AUDIT_GRPC_ADDR", ":9072"),
		HTTPAddr: getEnv("AUDIT_HTTP_ADDR", ":8072"),
		DB: data.Config{
			Host:            getEnv("DB_HOST", "localhost"),
			Port:            getEnvInt("DB_PORT", 5432),
			User:            getEnv("DB_USER", "ggid"),
			Password:        getEnv("DB_PASSWORD", "ggid"),
			Database:        getEnv("DB_DATABASE", "ggid"),
			SSLMode:         getEnv("DB_SSL_MODE", "disable"),
			MaxConns:        int32(getEnvInt("DB_MAX_CONNS", 20)),
			MinConns:        int32(getEnvInt("DB_MIN_CONNS", 2)),
			MaxConnLifetime: time.Duration(getEnvInt("DB_CONN_LIFETIME", 300)) * time.Second,
		},
		HashChainSecret: getEnv("AUDIT_HASH_CHAIN_SECRET", ""),
		NATS: consumer.Config{
			URL:        getEnv("NATS_URL", "nats://localhost:4222"),
			StreamName: getEnv("NATS_STREAM", "AUDIT"),
			Subject:    getEnv("NATS_SUBJECT", "audit.events"),
			Consumer:   getEnv("NATS_CONSUMER", "audit-db-writer"),
			// Five deliveries with the consumer's growing delay (2s, 10s, 50s,
			// 250s) span about five minutes: a short database blip costs attempts,
			// not events. After the last one the event is kept in
			// audit_dead_letters.
			MaxDeliver: getEnvInt("NATS_MAX_DELIVER", 5),
			BatchSize:  getEnvInt("NATS_BATCH_SIZE", 10),
		},
	}
}

func getEnv(key, def string) string {
	return httputil.GetEnv(key, def)
}

func getEnvInt(key string, def int) int {
	return httputil.GetEnvInt(key, def)
}
