package policy

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const objectStore = "platform/components/object-store"

func lookup(v any, path ...string) any {
	for _, key := range path {
		fields, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = fields[key]
	}
	return v
}

func objectStoreResources(t *testing.T) []object {
	return renderedTree(t, "platform/components", objectStore)
}

func TestObjectStoreEntrypointWithPartialGRPCSecurity(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile(filepath.Join(repoRoot(t), objectStore, "weed.sh"))
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	entrypoint := filepath.Join(directory, "weed.sh")
	if err := os.WriteFile(entrypoint, bytes.Replace(script, []byte("exec /usr/bin/weed"), []byte("exec echo started"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(directory, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	complete := map[string]string{"WEED_GRPC_COMPONENTS": "MASTER S3 CLIENT", "WEED_GRPC_SERVED": "MASTER S3", "WEED_GRPC_MASTER_ALLOWED_COMMONNAMES": "seaweedfs-hel1-internal", "WEED_GRPC_S3_ALLOWED_COMMONNAMES": "seaweedfs-hel1-internal"}
	var files []string
	for _, key := range []string{"WEED_GRPC_CA", "WEED_GRPC_MASTER_CERT", "WEED_GRPC_MASTER_KEY", "WEED_GRPC_S3_CERT", "WEED_GRPC_S3_KEY", "WEED_GRPC_CLIENT_CERT", "WEED_GRPC_CLIENT_KEY"} {
		file := filepath.Join(directory, key)
		if err := os.WriteFile(file, []byte("pem"), 0o600); err != nil {
			t.Fatal(err)
		}
		complete[key] = file
		files = append(files, key)
	}
	run := func(environment map[string]string) (string, error) {
		command := exec.Command("/bin/sh", entrypoint, "-logtostderr=true", "server")
		command.Env = []string{"PATH=/usr/bin:/bin"}
		for key, value := range environment {
			command.Env = append(command.Env, key+"="+value)
		}
		output, err := command.CombinedOutput()
		return string(output), err
	}
	if output, err := run(complete); err != nil || strings.TrimSpace(output) != "started -logtostderr=true server" {
		t.Fatalf("complete gRPC security refused: %v %s", err, output)
	}
	refuses := func(label string, environment map[string]string) {
		output, err := run(environment)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || strings.Contains(output, "started") {
			t.Errorf("%s: entrypoint started weed: %v %s", label, err, output)
		}
	}
	for key := range complete {
		if key == "WEED_GRPC_SERVED" {
			continue
		}
		environment := map[string]string{}
		for name, value := range complete {
			if name != key {
				environment[name] = value
			}
		}
		refuses(key+" unset", environment)
	}
	for _, key := range files {
		environment := map[string]string{}
		for name, value := range complete {
			environment[name] = value
		}
		environment[key] = empty
		refuses(key+" empty", environment)
	}
}
