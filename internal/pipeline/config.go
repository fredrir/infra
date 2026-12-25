package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type Toolchain struct {
	Bazel       string `json:"bazel"`
	Go          string `json:"go"`
	Dagger      string `json:"dagger"`
	Image       string `json:"image"`
	BazelSHA256 string `json:"bazel_sha256"`
	EngineImage string `json:"engine_image"`
}

func ReadToolchain(root string) (Toolchain, error) {
	var result Toolchain
	data, err := os.ReadFile(filepath.Join(root, "build", "toolchain.json"))
	if err != nil {
		return result, err
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return result, err
	}
	return result, nil
}
