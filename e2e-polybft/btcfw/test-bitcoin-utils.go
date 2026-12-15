package btcfw

import (
	"fmt"
	"os"
	"os/exec"
)

const (
	// EnvBitcoindBinary names the environment variable with the path of the bitcoind binary.
	// bitcoin-infrastructure's regtest package reads the same variable.
	EnvBitcoindBinary = "BITCOIND_BINARY"
	// EnvOrdBinary names the environment variable with the path of the ord binary.
	EnvOrdBinary = "ORD_BINARY"

	bitcoindBinaryName = "bitcoind"
	ordBinaryName      = "ord"
)

func tryResolveFromEnv(env, name string) string {
	if bin := os.Getenv(env); bin != "" {
		return bin
	}
	// fallback
	return name
}

// ResolveBitcoindBinary returns BITCOIND_BINARY if set, otherwise the bare name "bitcoind" (found on PATH).
func ResolveBitcoindBinary() string {
	return tryResolveFromEnv(EnvBitcoindBinary, bitcoindBinaryName)
}

// ResolveOrdBinary returns ORD_BINARY if set, otherwise the bare name "ord" (found on PATH).
func ResolveOrdBinary() string {
	return tryResolveFromEnv(EnvOrdBinary, ordBinaryName)
}

// CheckBitcoindBinary reports a clear error when bitcoind cannot be run, before a node is started.
func CheckBitcoindBinary() error {
	binary := ResolveBitcoindBinary()

	if _, err := exec.LookPath(binary); err != nil {
		return fmt.Errorf("bitcoind not found (%q): set %s to the bitcoind binary or add it to PATH: %w",
			binary, EnvBitcoindBinary, err)
	}

	return nil
}
