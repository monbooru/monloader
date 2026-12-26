package config

func Load(path, base string, seed func(*Config)) (*Config, error) {
	return file.Load(path, base, seed)
}

func Save(cfg *Config, path string) error { return file.Save(cfg, path) }
