package cache

import "github.com/mediasorter/mediasorter/internal/config"

func DefaultEnabledCfg(dbPath string) config.CacheConfig {
	c := config.DefaultCacheConfig()
	c.DatabasePath = dbPath
	return c
}

func DefaultDisabledCfg() config.CacheConfig {
	c := config.DefaultCacheConfig()
	c.Enabled = false
	return c
}
