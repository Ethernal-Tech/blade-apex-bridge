package tempofw

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	hostIP = "127.0.0.1"

	// LocalnetImage is the local Tempo node, pinned by digest so every run uses the same node.
	LocalnetImage = "ghcr.io/tempoxyz/tempo-localnet:1.19.0" +
		"@sha256:cbcfc18063d1031d4e0344177d6869f647f748c2eaea165f925ea1c798cac491"

	// localnetRPCPort is the JSON-RPC port inside the container
	localnetRPCPort = 8545

	// NodeLogFileName is the file the node log is written to when LogsDir is set.
	NodeLogFileName = "tempo-node.log"

	// the image health check needs ~12 s, its start period is 120 s
	healthyTimeout      = 2 * time.Minute
	healthyPollInterval = time.Second
	stopTimeoutSeconds  = 5
)

type TestTempoServerConfig struct {
	Port      int
	BlockTime time.Duration
	LogsDir   string
}

// TestTempoServer is a local Tempo node running in a docker container. Stop keeps the container
// (and the chain state) so Start can resume it; Stop(true) removes it.
type TestTempoServer struct {
	config        *TestTempoServerConfig
	containerName string
}

func NewTempoTestServer(config *TestTempoServerConfig) (*TestTempoServer, error) {
	srv := &TestTempoServer{
		config:        config,
		containerName: fmt.Sprintf("apex-e2e-tempo-%d", config.Port),
	}

	// a container left over by an interrupted run holds the port
	_ = srv.docker("rm", "-f", srv.containerName)

	if err := srv.docker(
		"run", "-d",
		"--name", srv.containerName,
		"-p", fmt.Sprintf("%s:%d:%d", hostIP, config.Port, localnetRPCPort),
		LocalnetImage,
		"--block-time", config.BlockTime.String(),
	); err != nil {
		return nil, err
	}

	return srv, srv.waitHealthy()
}

func (t *TestTempoServer) Start() error {
	if err := t.docker("start", t.containerName); err != nil {
		return err
	}

	return t.waitHealthy()
}

func (t *TestTempoServer) Stop(removeDB ...bool) error {
	t.saveLogs()

	if len(removeDB) > 0 && removeDB[0] {
		return t.docker("rm", "-f", t.containerName)
	}

	return t.docker("stop", "-t", strconv.Itoa(stopTimeoutSeconds), t.containerName)
}

func (t *TestTempoServer) NetworkAddress() string {
	return fmt.Sprintf("http://%s:%d", hostIP, t.config.Port)
}

func (t *TestTempoServer) waitHealthy() error {
	deadline := time.Now().UTC().Add(healthyTimeout)

	for time.Now().UTC().Before(deadline) {
		out, err := t.dockerOutput(
			"inspect", "--format", "{{.State.Running}} {{.State.Health.Status}}", t.containerName)
		if err != nil {
			return err
		}

		// the health check reports unhealthy only after its start period, so it will not recover
		switch status := strings.TrimSpace(out); {
		case status == "true healthy":
			return nil
		case status == "true unhealthy":
			t.saveLogs()

			return fmt.Errorf("tempo node %s is unhealthy", t.containerName)
		case strings.HasPrefix(status, "false "):
			t.saveLogs()

			return fmt.Errorf("tempo node %s exited before it became healthy", t.containerName)
		}

		time.Sleep(healthyPollInterval)
	}

	t.saveLogs()

	return fmt.Errorf("tempo node %s is not healthy after %s", t.containerName, healthyTimeout)
}

// saveLogs writes the container log to LogsDir; the container log is lost once it is removed
func (t *TestTempoServer) saveLogs() {
	if t.config.LogsDir == "" {
		return
	}

	// docker logs writes the node's stderr to its own stderr
	out, err := exec.Command("docker", "logs", t.containerName).CombinedOutput() //nolint:gosec // built from a port
	if err != nil {
		fmt.Printf("warning: failed to read tempo node logs: %v\n", err)

		return
	}

	logPath := filepath.Join(t.config.LogsDir, NodeLogFileName)
	if err := os.WriteFile(logPath, out, 0600); err != nil {
		fmt.Printf("warning: failed to write tempo node logs to %s: %v\n", logPath, err)
	}
}

func (t *TestTempoServer) docker(args ...string) error {
	_, err := t.dockerOutput(args...)

	return err
}

func (t *TestTempoServer) dockerOutput(args ...string) (string, error) {
	var stdout, stderr bytes.Buffer

	cmd := exec.Command("docker", args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}

	return stdout.String(), nil
}
