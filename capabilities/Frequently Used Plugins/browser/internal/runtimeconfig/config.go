package runtimeconfig

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

type Config struct {
	StateDir   string `json:"state_dir"`
	ChromePath string `json:"chrome_path"`
}

func pluginRoot() (string, error) {
	exe, err := os.Executable()
	if err == nil {
		dir := filepath.Dir(exe)
		if _, err := os.Stat(filepath.Join(dir, "config.json")); err == nil {
			return dir, nil
		}
	}
	return os.Getwd()
}

func Load() (Config, error) {
	root, err := pluginRoot()
	if err != nil {
		return Config{}, err
	}
	return LoadFrom(root)
}

func LoadFrom(root string) (Config, error) {
	path := filepath.Join(root, "config.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("config.json 不存在（%s）：照本目录 config.json.example 复制为 config.json 并填值——缺配置不用默认配置", path)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("config.json 解析失败: %v", err)
	}
	if cfg.StateDir == "" {
		return Config{}, fmt.Errorf("config.json 缺 state_dir：键名以 config.json.example 为准")
	}
	if cfg.ChromePath == "" {
		return Config{}, fmt.Errorf("config.json 缺 chrome_path：键名以 config.json.example 为准")
	}
	if !filepath.IsAbs(cfg.StateDir) {
		cfg.StateDir = filepath.Join(root, cfg.StateDir)
	}
	return cfg, nil
}

func StateFile(cfg Config, port int, suffix string) string {
	return filepath.Join(cfg.StateDir, fmt.Sprintf("okhuman-browser-%d.%s", port, suffix))
}
