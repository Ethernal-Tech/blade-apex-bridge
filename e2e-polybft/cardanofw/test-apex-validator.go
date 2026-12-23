package cardanofw

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"regexp"

	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/framework"
	"github.com/0xPolygon/polygon-edge/helper/common"
	btccommon "github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	btcwallet "github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	bn256 "github.com/Ethernal-Tech/bn256"
	secretsCardano "github.com/Ethernal-Tech/cardano-infrastructure/secrets"
	secretsHelper "github.com/Ethernal-Tech/cardano-infrastructure/secrets/helper"
	cardanoWallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	solanawallet "github.com/Ethernal-Tech/solana-infrastructure/wallet"
)

const (
	BridgingConfigsDir = "bridging-configs"
	BridgingLogsDir    = "bridging-logs"
	BridgingDBsDir     = "bridging-dbs"

	NexusDir = "nexus-test-logs"

	ValidatorComponentsConfigFileName = "vc_config.json"
	RelayerConfigFileName             = "relayer_config.json"
	DirectionsConfigFileName          = "directions_config.json"
	ChainIDsConfigFileName            = "chain_ids_config.json"
)

type CardanoWallet struct {
	Multisig    *cardanoWallet.Wallet `json:"multisig"`
	MultisigFee *cardanoWallet.Wallet `json:"fee"`
}

type TestApexValidator struct {
	ID          int
	APIPort     int
	dataDirPath string
	cluster     *framework.TestCluster
	server      *framework.TestServer
	node        *framework.Node
}

func NewTestApexValidator(
	dataDirPath string, id int, cluster *framework.TestCluster, server *framework.TestServer,
) *TestApexValidator {
	return &TestApexValidator{
		dataDirPath: filepath.Join(dataDirPath, fmt.Sprintf("validator_%d", id)),
		ID:          id,
		cluster:     cluster,
		server:      server,
	}
}

func (cv *TestApexValidator) GetBridgingConfigsDir() string {
	return filepath.Join(cv.dataDirPath, BridgingConfigsDir)
}

func (cv *TestApexValidator) GetValidatorComponentsConfig() string {
	return filepath.Join(cv.GetBridgingConfigsDir(), ValidatorComponentsConfigFileName)
}

// GetValidatorComponentsLog returns the path of the log file of the validator components.
func (cv *TestApexValidator) GetValidatorComponentsLog() string {
	return filepath.Join(cv.dataDirPath, BridgingLogsDir, "validator-components.log")
}

func (cv *TestApexValidator) GetRelayerConfig() string {
	return filepath.Join(cv.GetBridgingConfigsDir(), RelayerConfigFileName)
}

func (cv *TestApexValidator) GetDirectionsConfig() string {
	return filepath.Join(cv.GetBridgingConfigsDir(), DirectionsConfigFileName)
}

func (cv *TestApexValidator) GetChainIDsConfig() string {
	return filepath.Join(cv.GetBridgingConfigsDir(), ChainIDsConfigFileName)
}

func (cv *TestApexValidator) GetRelayerDataDir() string {
	return filepath.Join(cv.server.DataDir(), "relayer")
}

func (cv *TestApexValidator) GetNexusTestDir() string {
	return filepath.Join(cv.dataDirPath, NexusDir)
}

func (cv *TestApexValidator) CardanoWalletCreate(chain ChainID, walletType string) error {
	args := []string{
		walletCreateCommand,
		chainFlag, chain,
		validatorDataDirFlag, cv.server.DataDir(),
		showPkFlag,
	}

	if walletType != "" {
		args = append(args, typeFlag, walletType)
	}

	return RunCommand(ResolveApexBridgeBinary(), args, os.Stdout)
}

func (cv *TestApexValidator) SolanaWalletCreate(chain ChainID) (string, error) {
	args := []string{
		walletCreateCommand,
		chainFlag, chain,
		validatorDataDirFlag, cv.server.DataDir(),
		showPkFlag,
		typeFlag, "batcher-solana",
	}

	var outb bytes.Buffer

	err := RunCommand(ResolveApexBridgeBinary(), args, io.MultiWriter(os.Stdout, &outb))
	if err != nil {
		return "", err
	}

	output := outb.String()

	// Regular expressions for parsing the output
	pkey := regexp.MustCompile(`Signing Key|\s*=\s*([^\s]+)`)

	pkeyMatches := pkey.FindAllStringSubmatch(output, -1)

	if len(pkeyMatches) == 0 {
		return "", fmt.Errorf("no pkey found in output")
	}

	wallet, err := solanawallet.NewWalletFromPrivateKey(pkeyMatches[0][1])
	if err != nil {
		return "", fmt.Errorf("failed to create solana wallet: %w", err)
	}

	return wallet.PublicKey.String(), nil
}

// BitcoinWalletCreate creates the batcher wallet of the validator for a Bitcoin chain: two BIP340
// keys, one for the bridging multisig and one for the fee address. The keys are stored in the
// validator's secrets manager. The command prints the x-only public keys only (never the private
// keys) and they are returned.
func (cv *TestApexValidator) BitcoinWalletCreate(chain ChainID) (btcfw.ValidatorKeys, error) {
	args := []string{
		walletCreateCommand,
		chainFlag, chain,
		validatorDataDirFlag, cv.server.DataDir(),
		typeFlag, "batcher-bitcoin",
	}

	var outb bytes.Buffer

	err := RunCommand(ResolveApexBridgeBinary(), args, io.MultiWriter(os.Stdout, &outb))
	if err != nil {
		return btcfw.ValidatorKeys{}, err
	}

	keyRe := regexp.MustCompile(`Verifying Key\s*=\s*([0-9a-fA-F]{64})`)

	matches := keyRe.FindAllStringSubmatch(outb.String(), -1)
	if len(matches) != 2 {
		return btcfw.ValidatorKeys{}, fmt.Errorf("expected 2 bitcoin verifying keys in the output, found %d", len(matches))
	}

	payment, err := btcwallet.ParseXOnlyPubKeyHex(matches[0][1])
	if err != nil {
		return btcfw.ValidatorKeys{}, fmt.Errorf("multisig key: %w", err)
	}

	fee, err := btcwallet.ParseXOnlyPubKeyHex(matches[1][1])
	if err != nil {
		return btcfw.ValidatorKeys{}, fmt.Errorf("fee key: %w", err)
	}

	return btcfw.ValidatorKeys{Payment: payment, Fee: fee}, nil
}

// ReplaceBitcoinWallet gives the validator new Bitcoin keys and does not register them on Blade, so
// that everything it signs for the chain from its next start on is garbage to the others. The CLI
// wants the payment key that is replaced as a confirmation.
func (cv *TestApexValidator) ReplaceBitcoinWallet(chain ChainID, replaced btcfw.ValidatorKeys) error {
	return RunCommand(ResolveApexBridgeBinary(), []string{
		walletCreateCommand,
		chainFlag, chain,
		validatorDataDirFlag, cv.server.DataDir(),
		typeFlag, "batcher-bitcoin",
		"--force", "--confirm-rotate", hex.EncodeToString(replaced.Payment[:]),
	}, os.Stdout)
}

func (cv *TestApexValidator) RelayerWalletCreate(chain ChainID) (string, error) {
	args := []string{
		walletCreateCommand,
		chainFlag, chain,
		validatorDataDirFlag, cv.GetRelayerDataDir(),
	}

	// bitcoin keys are never printed, so --show-pk is rejected for them
	if chain != ChainIDBitcoin {
		args = append(args, showPkFlag)
	}

	switch chain {
	case ChainIDCardano, ChainIDPrime, ChainIDVector:
		args = append(args, typeFlag, "relayer-cardano")
	case ChainIDSolana:
		args = append(args, typeFlag, "relayer-solana")
	case ChainIDBitcoin:
		// the relayer address depends on the network, so the network is mandatory
		args = append(args, typeFlag, "relayer-bitcoin", "--btc-network", btccommon.NetworkRegtest.String())
	}

	var outb bytes.Buffer

	err := RunCommand(ResolveApexBridgeBinary(), args, io.MultiWriter(os.Stdout, &outb))
	if err != nil {
		return "", err
	}

	output := outb.String()

	// Regular expressions for parsing the output
	reRelayerAddress := regexp.MustCompile(`Address\s*=\s*([^\s]+)`)

	relayerAddressMatches := reRelayerAddress.FindAllStringSubmatch(output, -1)

	if len(relayerAddressMatches) == 0 {
		return "", fmt.Errorf("no relayer addresses found in output")
	}

	return relayerAddressMatches[0][1], nil
}

func (cv *TestApexValidator) RegisterChain(
	chain ChainID,
	tokenSupply *big.Int,
	nativeTokenSupply *big.Int,
	chainType uint8,
) error {
	return RunCommand(ResolveApexBridgeBinary(), []string{
		"register-chain",
		chainFlag, chain,
		chainIDsConfigFlag, cv.GetChainIDsConfig(),
		typeFlag, fmt.Sprint(chainType),
		validatorDataDirFlag, cv.server.DataDir(),
		"--token-supply", fmt.Sprint(tokenSupply),
		"--wrapped-token-supply", fmt.Sprint(nativeTokenSupply),
		bridgeURLFlag, cv.server.JSONRPCAddr(),
		bridgeAddrFlag, contracts.Bridge.String(),
	}, os.Stdout)
}

func (cv *TestApexValidator) GenerateConfigs(
	apiPort int,
	apiKey string,
	telemetryConfig string,
) error {
	cv.APIPort = apiPort
	logsPath := filepath.Join(cv.dataDirPath, BridgingLogsDir)
	dbsPath := filepath.Join(cv.dataDirPath, BridgingDBsDir)

	args := []string{
		generateConfigsCommand,
		validatorDataDirFlag, cv.server.DataDir(),
		outputDirFlag, cv.GetBridgingConfigsDir(),
		outputValidatorComponentsFileNameFlag, ValidatorComponentsConfigFileName,
		outputRelayerFileNameFlag, RelayerConfigFileName,
		"--bridge-node-url", cv.server.JSONRPCAddr(),
		"--bridge-sc-address", contracts.Bridge.String(),
		"--logs-path", logsPath,
		dbsPathFlag, dbsPath,
		"--api-port", fmt.Sprint(apiPort),
		"--api-keys", apiKey,
		"--telemetry", telemetryConfig,
	}

	if err := RunCommand(ResolveApexBridgeBinary(), args, os.Stdout); err != nil {
		return err
	}

	if err := common.CreateDirSafe(logsPath, 0770); err != nil {
		return err
	}

	return common.CreateDirSafe(dbsPath, 0770)
}

func (cv *TestApexValidator) GenerateChainIDsConfig(chainIDsConfigFile *ChainIDsConfigFile) error {
	bridgingConfigsDir := cv.GetBridgingConfigsDir()

	if err := common.CreateDirSafe(bridgingConfigsDir, 0770); err != nil {
		return err
	}

	fileName := path.Join(bridgingConfigsDir, ChainIDsConfigFileName)

	json, err := json.Marshal(*chainIDsConfigFile)
	if err != nil {
		return err
	}

	err = os.WriteFile(fileName, json, 0600)
	if err != nil {
		return err
	}

	return nil
}

func (cv *TestApexValidator) GenerateDirectionsConfig(directionConfigFile *DirectionConfigFile) error {
	fileName := path.Join(cv.GetBridgingConfigsDir(), DirectionsConfigFileName)

	json, err := json.Marshal(*directionConfigFile)
	if err != nil {
		return err
	}

	err = os.WriteFile(fileName, json, 0600)
	if err != nil {
		return err
	}

	return nil
}

func (cv *TestApexValidator) GenerateSkylineConfigs(
	apiPort int,
	apiKey string,
	telemetryConfig string,
) error {
	cv.APIPort = apiPort
	logsPath := filepath.Join(cv.dataDirPath, BridgingLogsDir)
	dbsPath := filepath.Join(cv.dataDirPath, BridgingDBsDir)

	args := []string{
		generateConfigsCommand, "skyline",
		validatorDataDirFlag, cv.server.DataDir(),
		outputDirFlag, cv.GetBridgingConfigsDir(),
		outputValidatorComponentsFileNameFlag, ValidatorComponentsConfigFileName,
		outputRelayerFileNameFlag, RelayerConfigFileName,
		"--bridge-node-url", cv.server.JSONRPCAddr(),
		"--bridge-sc-address", contracts.Bridge.String(),
		"--logs-path", logsPath,
		dbsPathFlag, dbsPath,
		"--api-port", fmt.Sprint(apiPort),
		"--api-keys", apiKey,
		"--telemetry", telemetryConfig,
	}

	if err := RunCommand(ResolveApexBridgeBinary(), args, os.Stdout); err != nil {
		return err
	}

	if err := common.CreateDirSafe(logsPath, 0770); err != nil {
		return err
	}

	return common.CreateDirSafe(dbsPath, 0770)
}

func (cv *TestApexValidator) Start(ctx context.Context, runAPI bool) (err error) {
	args := []string{
		"run-validator-components",
		configFlag, cv.GetValidatorComponentsConfig(),
		"--direction-config", cv.GetDirectionsConfig(),
		chainIDsConfigFlag, cv.GetChainIDsConfig(),
	}

	if runAPI {
		args = append(args, "--run-api")
	}

	cv.node, err = framework.NewNodeWithContext(ctx, ResolveApexBridgeBinary(), args, os.Stdout)

	return err
}

func (cv *TestApexValidator) Stop() error {
	if cv.node == nil {
		return errors.New("validator not started")
	}

	return cv.node.Stop()
}

func (cv *TestApexValidator) createEvmSpecificWallet(chainID, walletType string) error {
	return RunCommand(ResolveApexBridgeBinary(), []string{
		walletCreateCommand,
		chainFlag, chainID,
		validatorDataDirFlag, cv.server.DataDir(),
		typeFlag, walletType,
	}, os.Stdout)
}

func (cv *TestApexValidator) getEvmBatcherWallet() (*bn256.PrivateKey, error) {
	secretsMngr, err := cv.getSecretsManager(cv.server.DataDir())
	if err != nil {
		return nil, fmt.Errorf("failed to load wallet: %w", err)
	}

	bytes, err := secretsMngr.GetSecret(secretsCardano.ValidatorBLSKey)
	if err != nil {
		return nil, fmt.Errorf("failed to load wallet: %w", err)
	}

	bn256, err := bn256.UnmarshalPrivateKey(bytes)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal wallet: %w", err)
	}

	return bn256, nil
}

func (cv *TestApexValidator) getEvmRelayerWallet(chainID string) (*crypto.ECDSAKey, error) {
	secretsMngr, err := cv.getSecretsManager(cv.server.DataDir())
	if err != nil {
		return nil, fmt.Errorf("failed to load wallet: %w", err)
	}

	keyName := fmt.Sprintf("%s%s_%s", secretsCardano.OtherKeyLocalPrefix, chainID, "relayer_evm_key")

	strBytes, err := secretsMngr.GetSecret(keyName)
	if err != nil {
		return nil, fmt.Errorf("failed to load wallet: %w", err)
	}

	ecdsaRaw, err := hex.DecodeString(string(strBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve ecdsa key: %w", err)
	}

	pk, err := crypto.NewECDSAKeyFromRawPrivECDSA(ecdsaRaw)
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve ecdsa key: %w", err)
	}

	return pk, nil
}

func (cv *TestApexValidator) getSecretsManager(path string) (secretsCardano.SecretsManager, error) {
	return secretsHelper.CreateSecretsManager(&secretsCardano.SecretsManagerConfig{
		Path: path,
		Type: secretsCardano.Local,
	})
}
