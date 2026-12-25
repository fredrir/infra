package repolint

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestBuildEngineReadinessProbeFollowsItsSocket(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires python3")
	}
	var tasks []struct {
		Command struct{ Argv []string } `yaml:"ansible.builtin.command"`
	}
	if err := yaml.Unmarshal(read(t, filepath.Join(root(t), "ansible/roles/build_engine/tasks/readiness.yml")), &tasks); err != nil {
		t.Fatal(err)
	}
	var arguments []string
	for _, task := range tasks {
		if len(task.Command.Argv) == 4 && task.Command.Argv[0] == "python3" {
			arguments = append([]string{}, task.Command.Argv[1:]...)
		}
	}
	if len(arguments) == 0 {
		t.Skip("readiness.yml runs no python3 socket probe")
	}
	directory, err := os.MkdirTemp("/tmp", "infra-socket-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(directory) })
	socket := filepath.Join(directory, "engine.sock")
	arguments[len(arguments)-1] = socket
	probe := func() error { return exec.Command("python3", arguments...).Run() }
	if err := probe(); err == nil {
		t.Fatal("probe succeeded without a socket")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	defer listener.Close()
	if err := probe(); err != nil {
		t.Fatalf("probe failed against a listening socket: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := probe(); err == nil {
		t.Fatal("probe succeeded against a closed socket")
	}
}
