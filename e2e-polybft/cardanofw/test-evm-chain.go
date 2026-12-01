package cardanofw

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/command/genesis"
	"github.com/0xPolygon/polygon-edge/consensus/polybft"
	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2eindexer"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/framework"
	"github.com/0xPolygon/polygon-edge/helper/common"
	"github.com/0xPolygon/polygon-edge/jsonrpc"
	"github.com/0xPolygon/polygon-edge/txrelayer"
	"github.com/0xPolygon/polygon-edge/types"
	infracommon "github.com/Ethernal-Tech/cardano-infrastructure/common"
	"github.com/Ethernal-Tech/cardano-infrastructure/sendtx"
	"github.com/Ethernal-Tech/ethgo"
	"github.com/Ethernal-Tech/ethgo/abi"
	"github.com/stretchr/testify/require"
)

const (
	defaultFundEthTokenAmount        = uint64(100_000)
	defaultPremineEthTokenAmount     = uint64(100_000)
	defaultFundRelayerEthTokenAmount = uint64(5)

	initContractsTryCount      = 3
	initContractsRetryWaitTime = time.Second * 5
)

type TestEVMChainConfig struct {
	ChainID   string
	IsEnabled bool

	ValidatorCount         int
	InitialHotWalletAmount *big.Int // in wei
	FundAmount             *big.Int
	FundRelayerAmount      *big.Int
	PreminesAddresses      []types.Address
	PremineAmount          *big.Int
	StartingPort           int64
	ApexConfig             uint8
	BurnContractInfo       *polybft.BurnContractInfo
	AllowedDirections      []string
	MinBridgingFee         uint64
}

const (
	// GatewayBranch is the apex-evm-gateway branch the gateway contracts are deployed from.
	GatewayBranch = "fix/AD-1196-evm-replay-destination-reactor"

	// GatewayRepositoryURL is the apex-evm-gateway repository deploy-evm clones.
	GatewayRepositoryURL = "https://github.com/Ethernal-Tech/apex-evm-gateway"

	// deploy-evm --clone clones into <dir>/apex-evm-gateway and builds into its artifacts directory
	gatewayRepositoryName   = "apex-evm-gateway"
	gatewayArtifactsDirName = "artifacts"
)

func NewNexusChainConfig(isEnabled bool) *TestEVMChainConfig {
	return &TestEVMChainConfig{
		ChainID:        ChainIDNexus,
		IsEnabled:      isEnabled,
		ValidatorCount: 4,
		StartingPort:   int64(30400),
		BurnContractInfo: &polybft.BurnContractInfo{
			BlockNumber: 0,
			Address:     types.ZeroAddress,
		},
		ApexConfig:             genesis.ApexConfigNexus,
		InitialHotWalletAmount: big.NewInt(0),
		PremineAmount:          ethgo.Ether(defaultPremineEthTokenAmount),
		FundAmount:             ethgo.Ether(defaultFundEthTokenAmount),
		FundRelayerAmount:      ethgo.Ether(defaultFundRelayerEthTokenAmount),
		MinBridgingFee:         defaultMinBridgingFeeAmount,
	}
}

func NewRemoteNexusChainConfig(isEnabled bool) *TestEVMChainConfig {
	return &TestEVMChainConfig{
		ChainID:   ChainIDNexus,
		IsEnabled: isEnabled,
	}
}

type TestEVMChain struct {
	config        *TestEVMChainConfig
	admin         *crypto.ECDSAKey
	cluster       *framework.TestCluster
	jsonRPCAddr   string
	gatewayAddr   types.Address
	relayerWallet *crypto.ECDSAKey
	fundBlockNum  uint64
	indexer       e2eindexer.TxsExecutedComponent
	// gatewayArtifactsDir holds the gateway contracts InitContracts built, reused by DeployGatewayContracts
	gatewayArtifactsDir string
}

var _ ITestApexChain = (*TestEVMChain)(nil)

func NewTestEVMChain(config *TestEVMChainConfig) (ITestApexChain, error) {
	if !config.IsEnabled {
		getFlag := func(suffix string) string {
			return fmt.Sprintf("--%s-%s", config.ChainID, suffix)
		}

		return NewTestApexChainDummy([]string{
			getFlag("node-url"), "http://localhost:5500",
		}), nil
	}

	admin, err := crypto.GenerateECDSAKey()
	if err != nil {
		return nil, err
	}

	return &TestEVMChain{
		config:  config,
		admin:   admin,
		indexer: e2eindexer.NewTxsExecutedComponentDummy(),
	}, nil
}

func (ec *TestEVMChain) GetServerMust(t *testing.T, indx int) ITestApexChainServer {
	t.Helper()

	require.True(t, ec.cluster != nil && ec.cluster.Servers != nil && len(ec.cluster.Servers) > indx)

	return ec.cluster.Servers[indx]
}

func (ec *TestEVMChain) RunChain(t *testing.T) error {
	t.Helper()

	cluster := framework.NewTestCluster(t, ec.config.ValidatorCount,
		framework.WithPremine(ec.admin.Address()),
		framework.WithPremine(ec.config.PreminesAddresses...),
		framework.WithInitialPort(ec.config.StartingPort),
		framework.WithLogsDirSuffix(ec.config.ChainID),
		framework.WithBladeAdmin(ec.admin.Address().String()),
		framework.WithApexConfig(ec.config.ApexConfig),
		framework.WithBurnContract(ec.config.BurnContractInfo),
	)

	if err := cluster.WaitForBlock(1, time.Minute); err != nil {
		return err
	}

	fmt.Printf("%s chain setup done: port = %d\n", ec.config.ChainID, ec.config.StartingPort)

	ec.cluster = cluster
	ec.jsonRPCAddr = ec.cluster.Servers[0].JSONRPCAddr()

	return nil
}

func (ec *TestEVMChain) Stop() error {
	if ec.cluster != nil {
		ec.cluster.Stop()
	}

	return nil
}

func (ec *TestEVMChain) JSONRPC() (*jsonrpc.EthClient, error) {
	return JSONRPCClient(ec.jsonRPCAddr)
}

func (ec *TestEVMChain) CreateWallets(validator *TestApexValidator) error {
	_, err := validator.getEvmBatcherWallet()
	if err != nil {
		return err
	}

	if validator.ID == RunRelayerOnValidatorID {
		if err = validator.createEvmSpecificWallet("relayer-evm"); err != nil {
			return err
		}

		ec.relayerWallet, err = validator.getEvmRelayerWallet()
		if err != nil {
			return err
		}
	}

	return nil
}

func (ec *TestEVMChain) CreateAddresses(
	bladeAdmin *crypto.ECDSAKey, bridgeURL string,
) error {
	return nil
}

func (ec *TestEVMChain) FundWallets(ctx context.Context) error {
	privateKey, err := ec.GetAdminPrivateKey()
	if err != nil {
		return err
	}

	if ec.config.FundRelayerAmount != nil && ec.config.FundRelayerAmount.BitLen() > 0 {
		_, err = ec.sendTx(privateKey, ec.relayerWallet.Address().String(), ec.config.FundRelayerAmount, nil)
		if err != nil {
			return err
		}
	}

	if ec.config.FundAmount != nil && ec.config.FundAmount.BitLen() > 0 {
		receipt, err := ec.sendTx(privateKey, ec.gatewayAddr.String(), ec.config.FundAmount, nil)
		if err != nil {
			return err
		}

		ec.fundBlockNum = receipt.BlockNumber
	}

	return nil
}

func (ec *TestEVMChain) InitContracts(
	ctx context.Context, bridgeAdmin *crypto.ECDSAKey, bridgeURL string,
) error {
	pk, err := ec.admin.MarshallPrivateKey()
	if err != nil {
		return err
	}

	bridgeAdminPk, err := bridgeAdmin.MarshallPrivateKey()
	if err != nil {
		return err
	}

	workingDirectory := filepath.Join(os.TempDir(), "deploy-apex-bridge-evm-gateway")
	params := []string{
		deployEvmCommand,
		urlFlag, ec.jsonRPCAddr,
		keyFlag, hex.EncodeToString(pk),
		bridgeURLFlag, bridgeURL,
		bridgeAddrFlag, contracts.Bridge.String(),
		"--bridge-key", hex.EncodeToString(bridgeAdminPk),
		dirFlag, workingDirectory,
		"--clone",
		"--branch", GatewayBranch,
	}

	execute := func() (types.Address, error) {
		// if everything works fine, the working directory will be reused
		if err := common.CreateDirSafe(workingDirectory, 0750); err != nil {
			return types.Address{}, err
		}

		return runDeployEVM(params)
	}

	tryCounter := 0

	for {
		gatewayAddr, err := execute()
		if err == nil {
			ec.gatewayAddr = gatewayAddr
			ec.gatewayArtifactsDir = filepath.Join(workingDirectory, gatewayRepositoryName, gatewayArtifactsDirName)

			return nil
		}

		tryCounter++
		if tryCounter >= initContractsTryCount {
			return err
		}

		// remove directory if something went wrong and try again
		if err := common.RemoveDirSafe(workingDirectory); err != nil {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(initContractsRetryWaitTime):
		}
	}
}

// DeployGatewayContracts deploys one more, independent set of gateway contracts (proxies included) on the
// chain, from the contracts InitContracts built. The validator set is read from the Blade bridge, so the
// new Gateway accepts the same BLS signatures as the one the bridge uses. No bridge key is passed, so the
// Blade bridge is left pointing to the original Gateway. The new Gateway is funded with fundAmount wei.
func (ec *TestEVMChain) DeployGatewayContracts(bridgeURL string, fundAmount *big.Int) (types.Address, error) {
	if ec.gatewayArtifactsDir == "" {
		return types.Address{}, errors.New("gateway contracts are not built: InitContracts must run first")
	}

	pk, err := ec.admin.MarshallPrivateKey()
	if err != nil {
		return types.Address{}, err
	}

	gatewayAddr, err := runDeployEVM([]string{
		deployEvmCommand,
		urlFlag, ec.jsonRPCAddr,
		keyFlag, hex.EncodeToString(pk),
		bridgeURLFlag, bridgeURL,
		bridgeAddrFlag, contracts.Bridge.String(),
		dirFlag, ec.gatewayArtifactsDir,
	})
	if err != nil {
		return types.Address{}, err
	}

	if fundAmount != nil && fundAmount.Sign() > 0 {
		privateKey, err := ec.GetAdminPrivateKey()
		if err != nil {
			return types.Address{}, err
		}

		if _, err := ec.sendTx(privateKey, gatewayAddr.String(), fundAmount, nil); err != nil {
			return types.Address{}, fmt.Errorf("failed to fund gateway %s: %w", gatewayAddr, err)
		}
	}

	return gatewayAddr, nil
}

// runDeployEVM runs deploy-evm and returns the Gateway proxy address from its output.
func runDeployEVM(params []string) (types.Address, error) {
	var b bytes.Buffer

	if err := RunCommand(ResolveApexBridgeBinary(), params, io.MultiWriter(os.Stdout, &b)); err != nil {
		return types.Address{}, err
	}

	reGateway := regexp.MustCompile(`Gateway Proxy Address\s*=\s*0x([a-fA-F0-9]+)`)

	if match := reGateway.FindStringSubmatch(b.String()); len(match) > 0 {
		return types.StringToAddress(match[1]), nil
	}

	return types.Address{}, errors.New("cannot find gateway address")
}

// UpgradeGatewayContracts runs deploy-evm upgrade for the given gateway contracts ("Name:proxyAddress").
// With clone it first clones and builds GatewayBranch into dir; without it, dir must already hold the
// built repository.
func (ec *TestEVMChain) UpgradeGatewayContracts(dir string, clone bool, contracts ...string) error {
	pk, err := ec.admin.MarshallPrivateKey()
	if err != nil {
		return err
	}

	params := []string{
		deployEvmCommand, "upgrade",
		urlFlag, ec.jsonRPCAddr,
		keyFlag, hex.EncodeToString(pk),
		dirFlag, dir,
	}

	if clone {
		params = append(params, "--clone", "--branch", GatewayBranch, "--repo", GatewayRepositoryURL)
	}

	for _, contract := range contracts {
		params = append(params, "--contract", contract)
	}

	return RunCommand(ResolveApexBridgeBinary(), params, os.Stdout)
}

func (ec *TestEVMChain) RegisterChain(validator *TestApexValidator) error {
	return validator.RegisterChain(
		ec.config.ChainID, WeiToDfm(ec.config.InitialHotWalletAmount), ChainTypeEVM)
}

func (ec *TestEVMChain) GenerateChainConfigs(
	indx int,
	validator *TestApexValidator,
) error {
	server := ec.cluster.Servers[indx%len(ec.cluster.Servers)]
	dbsPath := filepath.Join(validator.dataDirPath, BridgingDBsDir)

	// the batcher binds every batch to the numeric EVM chain id, read here from the running chain
	rpc, err := JSONRPCClient(server.JSONRPCAddr())
	if err != nil {
		return err
	}

	evmChainID, err := rpc.ChainID()
	if err != nil {
		return fmt.Errorf("failed to get evm chain id for %s: %w", ec.ChainID(), err)
	}

	args := make([]string, 0, 18+2*len(ec.config.AllowedDirections))
	args = append(args,
		"generate-configs", "evm-chain",
		"--chain-id", ec.ChainID(),
		"--evm-node-url", server.JSONRPCAddr(),
		"--evm-chain-id", evmChainID.String(),
		"--output-dir", validator.GetBridgingConfigsDir(),
		"--output-validator-components-file-name", ValidatorComponentsConfigFileName,
		"--output-relayer-file-name", RelayerConfigFileName,
		"--dbs-path", dbsPath,
		"--relayer-data-dir", validator.server.DataDir(),
	)

	for _, direction := range ec.config.AllowedDirections {
		args = append(args, "--allowed-directions", direction)
	}

	return RunCommand(ResolveApexBridgeBinary(), args, os.Stdout)
}

func (ec *TestEVMChain) PopulateApexSystem(apexSystem *ApexSystem) error {
	if ec.config.ChainID == ChainIDNexus {
		apexSystem.NexusInfo = EVMChainInfo{
			GatewayAddress: ec.gatewayAddr,
			JSONRPCAddr:    ec.jsonRPCAddr,
			RelayerAddress: ec.relayerWallet.Address(),
			AdminKey:       ec.admin,
			FundBlockNum:   ec.fundBlockNum,
		}
	}

	return nil
}

func (ec *TestEVMChain) UpdateTxSendChainConfiguration(_ map[string]sendtx.ChainConfig) {
}

func (ec *TestEVMChain) ChainID() string {
	return ec.config.ChainID
}

func (ec *TestEVMChain) GetAddressBalance(ctx context.Context, addr string) (*big.Int, error) {
	rpc, err := ec.JSONRPC()
	if err != nil {
		return nil, err
	}

	amount, err := infracommon.ExecuteWithRetry(ctx, func(ctx context.Context) (*big.Int, error) {
		return rpc.GetBalance(types.StringToAddress(addr), jsonrpc.LatestBlockNumberOrHash)
	})
	if err != nil {
		return nil, err
	}

	return amount, err
}

func (ec *TestEVMChain) GetBridgingFee(
	_ context.Context,
	_ string,
	_ []sendtx.BridgingTxReceiver,
	bridgingFee uint64,
	_ string,
) (uint64, error) {
	return bridgingFee, nil
}

func (ec *TestEVMChain) CreateMetadata(
	senderAddr string,
	dstChainID string,
	receivers []sendtx.BridgingTxReceiver,
	bridgingFee uint64,
) ([]byte, error) {
	return nil, nil
}

func (ec *TestEVMChain) BridgingRequest(
	ctx context.Context, destChainID ChainID, privateKey string, receivers map[string]*big.Int, feeAmount *big.Int,
) (string, error) {
	params := make([]string, 0, 15+2*len(receivers))
	params = append(params,
		"sendtx",
		"--tx-type", "evm",
		"--gateway-addr", ec.gatewayAddr.String(),
		fmt.Sprintf("--%s-url", ec.config.ChainID), ec.jsonRPCAddr,
		keyFlag, privateKey,
		"--chain-src", ec.config.ChainID,
		"--chain-dst", destChainID,
		"--fee", feeAmount.String(),
	)

	for addr, amount := range receivers {
		params = append(params,
			"--receiver", fmt.Sprintf("%s:%s", addr, amount),
		)
	}

	var outb bytes.Buffer

	if err := RunCommand(ResolveApexBridgeBinary(), params, io.MultiWriter(os.Stdout, &outb)); err != nil {
		return "", err
	}

	output := outb.String()
	reTxHash := regexp.MustCompile(`Tx Hash\s*=\s*([^\s]+)`)

	if match := reTxHash.FindStringSubmatch(output); len(match) > 0 {
		ec.indexer.Add(match[1])

		return match[1], nil
	}

	return "", errors.New("tx hash not found in command output")
}

func (ec *TestEVMChain) DirectBridgingRequest(
	dstChainID uint8,
	privateKey string,
	receivers map[string]ReceiverAmount,
	feeAmount *big.Int,
) (
	string, error,
) {
	contractAddress := types.StringToAddress(ec.gatewayAddr.String())

	// Build ReceiverWithdraw tuples from the receivers map
	type gatewayReceiverWithdraw struct {
		Receiver string   `abi:"receiver"`
		Amount   *big.Int `abi:"amount"`
	}

	gatewayReceivers := make([]gatewayReceiverWithdraw, 0, len(receivers))
	totalTokenAmount := big.NewInt(0)

	for addr, ra := range receivers {
		gatewayReceivers = append(gatewayReceivers, gatewayReceiverWithdraw{
			Receiver: addr,
			Amount:   ra.Amount,
		})

		totalTokenAmount.Add(totalTokenAmount, ra.Amount)
	}

	totalAmount := big.NewInt(0)
	totalAmount.Add(totalAmount, feeAmount)
	totalAmount.Add(totalAmount, totalTokenAmount)

	txRelayer, err := txrelayer.NewTxRelayer(
		txrelayer.WithIPAddress(ec.jsonRPCAddr),
		txrelayer.WithReceiptsTimeout(1*time.Minute),
		txrelayer.WithEstimateGasFallback(),
		txrelayer.WithWriter(os.Stdout),
	)
	if err != nil {
		return "", err
	}

	privateKeyECDSA, err := crypto.HexToECDSA(privateKey)
	if err != nil {
		return "", err
	}

	key := crypto.NewECDSAKey(privateKeyECDSA)

	// Encode and send Gateway.withdraw(chainID, receivers, feeAmount, operationFee)
	withdrawMethod, err := abi.NewMethod(
		"function withdraw(uint8 _destinationChainId, " +
			"(string receiver,uint256 amount)[] _receivers, " +
			"uint256 _fee) payable",
	)
	if err != nil {
		return "", err
	}

	withdrawData, err := withdrawMethod.Encode([]interface{}{
		dstChainID,
		gatewayReceivers,
		feeAmount,
	})
	if err != nil {
		return "", fmt.Errorf("failed to encode withdraw call: %w", err)
	}

	receipt, err := txRelayer.SendTransaction(types.NewTx(types.NewLegacyTx(
		types.WithFrom(key.Address()),
		types.WithTo(&contractAddress),
		types.WithValue(totalAmount),
		types.WithInput(withdrawData),
	)), key)
	if err != nil {
		return "", fmt.Errorf("failed to send withdraw tx: %w", err)
	}

	if receipt.Status != uint64(types.ReceiptSuccess) {
		return "", fmt.Errorf("transaction receipt status is unsuccessful: %d", receipt.Status)
	}

	return receipt.TransactionHash.String(), nil
}

func (ec *TestEVMChain) SendTx(
	ctx context.Context, privateKey string, metadata []byte, receivers []GenericTxReceiver,
) (string, error) {
	if ln := len(receivers); ln != 1 {
		return "", fmt.Errorf("evm SendTx currently supports only one receiver but got %d", ln)
	}

	rec, err := ec.sendTx(privateKey, receivers[0].Addr, receivers[0].Amount, metadata)
	if err != nil {
		return "", err
	}

	return rec.TransactionHash.String(), nil
}

func (ec *TestEVMChain) GetHotWalletAddress() string {
	return ec.gatewayAddr.String()
}

func (ec *TestEVMChain) GetAdminPrivateKey() (string, error) {
	key, err := ec.admin.MarshallPrivateKey()
	if err != nil {
		return "", err
	}

	return hex.EncodeToString(key), nil
}

func (ec *TestEVMChain) GetIndexer() e2eindexer.TxsExecutedComponent {
	return ec.indexer
}

func (ec *TestEVMChain) sendTx(
	privateKey string, receiver string, amount *big.Int, data []byte,
) (*ethgo.Receipt, error) {
	privateKeyECDSA, err := crypto.HexToECDSA(privateKey)
	if err != nil {
		return nil, err
	}

	txRelayer, err := txrelayer.NewTxRelayer(
		txrelayer.WithIPAddress(ec.jsonRPCAddr),
		txrelayer.WithReceiptsTimeout(1*time.Minute),
		txrelayer.WithEstimateGasFallback(),
	)
	if err != nil {
		return nil, err
	}

	key := crypto.NewECDSAKey(privateKeyECDSA)
	receiverAddr := types.StringToAddress(receiver)

	receipt, err := txRelayer.SendTransaction(types.NewTx(types.NewLegacyTx(
		types.WithFrom(key.Address()),
		types.WithValue(amount),
		types.WithInput(data),
		types.WithTo(&receiverAddr),
	)), key)
	if err != nil {
		return nil, err
	} else if receipt.Status != uint64(types.ReceiptSuccess) {
		return nil, fmt.Errorf("fund relayer failed: %d", receipt.Status)
	}

	return receipt, nil
}
