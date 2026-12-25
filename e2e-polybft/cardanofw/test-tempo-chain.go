package cardanofw

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2eindexer"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/tempofw"
	"github.com/0xPolygon/polygon-edge/jsonrpc"
	"github.com/0xPolygon/polygon-edge/types"
	infrawallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	"github.com/Ethernal-Tech/ethgo/abi"
	"github.com/stretchr/testify/require"
)

const (
	// TempoGatewayBranch is the apex-evm-gateway branch with the Tempo gateway (currency is a TIP-20 token)
	TempoGatewayBranch = "feat/skyline-tempo"

	// TempoGatewayDirEnv names a local apex-evm-gateway checkout of TempoGatewayBranch with compiled
	// contracts; when set, the Tempo gateway is deployed from it instead of cloning the branch
	TempoGatewayDirEnv = "TEMPO_GATEWAY_DIR"

	// one USD in the 6-decimal units of Tempo stablecoins
	tempoUSD = int64(1_000_000)

	// Tempo produces a block every 500 ms and validators see the chain up to 11 blocks apart,
	// so the batcher needs a longer TTL and a wider rounding window than the 18-decimal EVM defaults
	tempoTTLBlockNumberInc      = 600
	tempoBlockRoundingThreshold = 120
	tempoNoBatchPeriodPercent   = 0.2
	tempoPollIntervalMs         = 2000
	tempoSyncBatchSize          = 100

	// every test user gets this much of a currency token the test creates
	tempoUserCurrencyAmount = 1_000_000 * tempoUSD

	tempoTestnetRPCURL = "https://rpc.moderato.tempo.xyz"
)

// tempoTestnetOUSDAddress is OUSD, the currency of the bridge on Moderato
var tempoTestnetOUSDAddress = types.StringToAddress("0x20c0000000000000000000006a37da5c996874be")

// NewTempoChainConfig returns the config of a local Tempo chain. The currency is pathUSD unless
// CreateCurrencyToken is set; every amount is in the 6-decimal units of Tempo stablecoins.
func NewTempoChainConfig(isEnabled bool) *TestEVMChainConfig {
	return &TestEVMChainConfig{
		ChainID:                ChainIDTempo,
		IsEnabled:              isEnabled,
		StartingPort:           int64(31200),
		InitialHotWalletAmount: big.NewInt(0),
		FundAmount:             big.NewInt(100_000 * tempoUSD),
		MinBridgingFee:         big.NewInt(tempoUSD),
		FeeAddrBridging:        big.NewInt(tempoUSD / 2),
		MinBridgingAmount:      big.NewInt(tempoUSD),
		MinTokenBridgingAmount: big.NewInt(1),
		MinOperationFee:        big.NewInt(tempoUSD / 10),
		CurrencyID:             PathUSDTokenID,
		// the production setting; the local node's finalized block lags ~63 blocks (~31 s) behind latest
		ConfirmationStrategy: ConfirmationStrategyFinalized,
		TreasuryAddress:      defaultEvmTreasuryAddress,
		GatewayBranch:        TempoGatewayBranch,
		GatewayDir:           os.Getenv(TempoGatewayDirEnv),
		CurrencyToken:        true,
		LockUnlockTokens:     []EVMTokenInfo{},
		// AP3X is the only asset bridged to Tempo; the currency only pays fees
		MintTokens: []EVMTokenInfo{
			{
				ID:     TAP3XTokenID,
				Name:   TAP3XTokenName,
				Symbol: TAP3XTokenName,
			},
		},
	}
}

// NewRemoteTempoChainConfig returns the config of a deployed Tempo chain whose currency is OUSD.
// The fees are in the 6-decimal units of Tempo stablecoins.
func NewRemoteTempoChainConfig(
	minBridgingFee, minOperationFee *big.Int, treasuryAddress string, tokensAddrs map[uint16]Token,
) *TestEVMChainConfig {
	return &TestEVMChainConfig{
		ChainID:            ChainIDTempo,
		IsEnabled:          true,
		MinBridgingFee:     minBridgingFee,
		MinOperationFee:    minOperationFee,
		CurrencyID:         OUSDTokenID,
		TreasuryAddress:    treasuryAddress,
		CurrencyToken:      true,
		LockUnlockTokens:   []EVMTokenInfo{},
		MintTokens:         []EVMTokenInfo{},
		ConfigurableTokens: getEvmConfigurableTokens(tokensAddrs),
	}
}

// NewRemoteTestTempoChain returns a deployed Tempo chain; info.CurrencyTokenAddress is the currency
func NewRemoteTestTempoChain(config *TestEVMChainConfig, info EVMChainInfo) *TestTempoChain {
	return &TestTempoChain{
		TestEVMChain: &TestEVMChain{
			config:                config,
			gatewayAddr:           info.GatewayAddress,
			nativeTokenWalletAddr: info.NativeTokenWalletAddress,
			jsonRPCAddr:           info.JSONRPCAddr,
			indexer:               e2eindexer.NewTxsExecutedComponentDummy(),
		},
		currencyToken: info.CurrencyTokenAddress,
	}
}

// TestTempoChain is an EVM chain on a local Tempo node. Tempo has no native coin: the currency is
// the TIP-20 pathUSD, gas is paid in a TIP-20 fee token and transactions with value are rejected.
type TestTempoChain struct {
	*TestEVMChain

	server         *tempofw.TestTempoServer
	policies       *tempofw.Policies
	currencyToken  types.Address
	relayerDataDir string
}

var _ ITestApexChain = (*TestTempoChain)(nil)

func NewTestTempoChain(config *TestEVMChainConfig) (ITestApexChain, error) {
	if !config.IsEnabled {
		return NewTestApexChainDummy([]string{
			fmt.Sprintf("--%s-node-url", config.ChainID), localhostURL,
		}), nil
	}

	admin, err := crypto.GenerateECDSAKey()
	if err != nil {
		return nil, err
	}

	return &TestTempoChain{
		TestEVMChain: &TestEVMChain{
			config:  config,
			admin:   admin,
			indexer: e2eindexer.NewTxsExecutedComponentDummy(),
		},
	}, nil
}

func (tc *TestTempoChain) RunChain(t *testing.T) error {
	t.Helper()

	logsDir, err := tempofw.NewLogsDir(t)
	if err != nil {
		return err
	}

	tc.server, err = tempofw.NewTempoTestServer(&tempofw.TestTempoServerConfig{
		Port:      int(tc.config.StartingPort),
		BlockTime: tempofw.DefaultBlockTime,
		LogsDir:   logsDir,
	})
	if err != nil {
		return err
	}

	tc.jsonRPCAddr = tc.server.NetworkAddress()

	// the admin deploys the gateway and funds its hot wallet
	if err := tempofw.FundAddress(context.Background(), tc.jsonRPCAddr, tc.admin.Address()); err != nil {
		return err
	}

	tc.policies, err = tempofw.NewPolicies(tc.jsonRPCAddr)
	if err != nil {
		return err
	}

	tc.currencyToken = tempofw.PathUSDAddress

	if tc.config.OUSDCurrency {
		tc.currencyToken = tempofw.OUSDAddress
	}

	if tc.config.CreateCurrencyToken {
		tc.currencyToken, err = tc.policies.CreateToken(tc.admin, "Bridge Currency USD", "BCUSD")
		if err != nil {
			return err
		}
	}

	fmt.Printf("%s chain setup done: port = %d\n", tc.config.ChainID, tc.config.StartingPort)

	return nil
}

func (tc *TestTempoChain) Stop() error {
	if tc.server == nil {
		return nil
	}

	return tc.server.Stop(true)
}

func (tc *TestTempoChain) GetServerMust(t *testing.T, indx int) ITestApexChainServer {
	t.Helper()

	require.True(t, tc.server != nil && indx == 0)

	return tc.server
}

func (tc *TestTempoChain) CreateWallets(validator *TestApexValidator) error {
	if err := tc.TestEVMChain.CreateWallets(validator); err != nil {
		return err
	}

	if validator.ID == RunRelayerOnValidatorID {
		tc.relayerDataDir = validator.server.DataDir()
	}

	return nil
}

func (tc *TestTempoChain) InitContracts(
	ctx context.Context, bridgeAdmin *crypto.ECDSAKey, bridgeURL, chainIDsConfig string,
) error {
	return tc.deployGateway(ctx, bridgeAdmin, bridgeURL, chainIDsConfig,
		"--currency-token", tc.currencyToken.String(),
		"--decimals", strconv.Itoa(tempofw.Decimals),
	)
}

// FundWallets funds the relayer and the test users, sets the relayer's fee token and adds currency
// liquidity to the gateway. pathUSD is the default fee token, so the users pay gas without setting one.
func (tc *TestTempoChain) FundWallets(ctx context.Context) error {
	for _, addr := range append([]types.Address{tc.relayerWallet.Address()}, tc.config.PreminesAddresses...) {
		if err := tempofw.FundAddress(ctx, tc.jsonRPCAddr, addr); err != nil {
			return err
		}
	}

	if tc.config.CreateCurrencyToken {
		if err := tc.policies.Mint(tc.admin, tc.currencyToken, tc.admin.Address(), tc.config.FundAmount); err != nil {
			return err
		}

		for _, addr := range tc.config.PreminesAddresses {
			if err := tc.policies.Mint(
				tc.admin, tc.currencyToken, addr, big.NewInt(tempoUserCurrencyAmount)); err != nil {
				return err
			}
		}
	}

	if err := RunCommand(ResolveApexBridgeBinary(), []string{
		bridgeAdminCommand, "set-relayer-fee-token",
		chainFlag, tc.ChainID(),
		"--node-url", tc.jsonRPCAddr,
		relayerDataDirFlag, tc.relayerDataDir,
		"--fee-token", tempofw.PathUSDAddress.String(),
	}, os.Stdout); err != nil {
		return err
	}

	return tc.FundGateway(tc.config.FundAmount)
}

// DrainRelayerFeeToken takes all of the relayer's fee token (pathUSD), so it cannot pay for transactions
// until FundRelayer. The relayer's fee token preference keeps it from paying with another token.
func (tc *TestTempoChain) DrainRelayerFeeToken() error {
	return tc.policies.Drain(tc.relayerWallet, tc.admin, tempofw.PathUSDAddress)
}

// FundRelayer funds the relayer from the faucet
func (tc *TestTempoChain) FundRelayer(ctx context.Context) error {
	return tempofw.FundAddress(ctx, tc.jsonRPCAddr, tc.relayerWallet.Address())
}

// TransferCurrency sends amount of the currency, in currency units, from the sender to the receiver
func (tc *TestTempoChain) TransferCurrency(sender *crypto.ECDSAKey, to types.Address, amount *big.Int) error {
	return tc.policies.Transfer(sender, tc.currencyToken, to, amount)
}

// FundGateway moves amount of the admin's currency into the gateway hot wallet
func (tc *TestTempoChain) FundGateway(amount *big.Int) error {
	return tc.runGatewayAdmin("gateway-fund", "--amount", amount.String())
}

func (tc *TestTempoChain) GenerateChainConfigs(indx int, validator *TestApexValidator) error {
	args, err := tc.generateConfigsArgs(tc.jsonRPCAddr, validator)
	if err != nil {
		return err
	}

	args = append(args,
		"--evm-decimals", strconv.Itoa(tempofw.Decimals),
		"--evm-check-receivers",
		"--evm-relayer-fee-token-gas",
		"--evm-num-block-confirmations", "0",
		"--evm-ttl-block-inc", strconv.Itoa(tempoTTLBlockNumberInc),
		"--evm-block-rounding-threshold", strconv.Itoa(tempoBlockRoundingThreshold),
		"--evm-no-batch-period-percent", strconv.FormatFloat(tempoNoBatchPeriodPercent, 'f', -1, 64),
		"--evm-poll-interval", strconv.Itoa(tempoPollIntervalMs),
		"--evm-sync-batch-size", strconv.Itoa(tempoSyncBatchSize),
	)

	return RunCommand(ResolveApexBridgeBinary(), args, os.Stdout)
}

func (tc *TestTempoChain) PopulateApexSystem(t *testing.T, apexSystem *ApexSystem) error {
	t.Helper()

	apexSystem.TempoInfo = tc.getChainInfo(t)
	apexSystem.TempoInfo.NativeTokenWalletAddress = tc.nativeTokenWalletAddr
	apexSystem.TempoInfo.CurrencyTokenAddress = tc.currencyToken

	return nil
}

// GetAddressBalance returns the currency balance in wei, like every chain's balance in the tests:
// eth_getBalance on Tempo returns a placeholder
func (tc *TestTempoChain) GetAddressBalance(ctx context.Context, addr string) (map[string]*big.Int, error) {
	balances, err := tc.GetAddressBalanceWithTokenName(ctx, addr, tc.currencyToken.String())
	if err != nil {
		return nil, err
	}

	return map[string]*big.Int{
		infrawallet.AdaTokenName: balances[tc.currencyToken.String()],
	}, nil
}

// GetAddressBalanceWithTokenName returns the balance of a TIP-20 token in wei (every Tempo stablecoin has
// 6 decimals, like dfm)
func (tc *TestTempoChain) GetAddressBalanceWithTokenName(
	ctx context.Context, addr string, tokenName string,
) (map[string]*big.Int, error) {
	if tokenName == infrawallet.AdaTokenName {
		return tc.GetAddressBalance(ctx, addr)
	}

	balances, err := tc.TestEVMChain.GetAddressBalanceWithTokenName(ctx, addr, tokenName)
	if err != nil {
		return nil, err
	}

	for token, amount := range balances {
		balances[token] = DfmToWei(amount)
	}

	return balances, nil
}

// BridgingRequest sends the request with the receiver amounts converted from wei to currency units.
// The fees come from the chain config, which is already in currency units.
func (tc *TestTempoChain) BridgingRequest(brParams BridgingRequestParams) (string, error) {
	receivers := make(map[string]ReceiverAmount, len(brParams.Receivers))

	for addr, receiver := range brParams.Receivers {
		receivers[addr] = ReceiverAmount{TokenID: receiver.TokenID, Amount: WeiToDfm(receiver.Amount)}
	}

	brParams.Receivers = receivers

	return tc.TestEVMChain.BridgingRequest(brParams)
}

// IsReceiverAllowed reports whether the gateway can credit the receiver with the token
func (tc *TestTempoChain) IsReceiverAllowed(tokenID uint16, receiver types.Address) (bool, error) {
	return callGateway[bool](tc, isReceiverAllowedMethod, tokenID, receiver)
}

// PauseGateway pauses the gateway: deposits and withdrawals revert until it is unpaused
func (tc *TestTempoChain) PauseGateway() error {
	return tc.runGatewayAdmin("gateway-pause")
}

func (tc *TestTempoChain) UnpauseGateway() error {
	return tc.runGatewayAdmin("gateway-unpause")
}

func (tc *TestTempoChain) IsGatewayPaused() (bool, error) {
	return callGateway[bool](tc, gatewayPausedMethod)
}

// SetMinAmounts sets the gateway minimums; every amount is in currency units
func (tc *TestTempoChain) SetMinAmounts(
	minFee, minBridgingAmount, minTokenBridgingAmount, minOperationFee *big.Int,
) error {
	args := []string{
		"--decimals", strconv.Itoa(tempofw.Decimals),
		"--min-bridging-amount", minBridgingAmount.String(),
		"--min-token-bridging-amount", minTokenBridgingAmount.String(),
		"--min-operation-fee", minOperationFee.String(),
	}

	if minFee != nil {
		args = append(args, "--min-fee", minFee.String())
	}

	return tc.runGatewayAdmin("set-min-amounts", args...)
}

// MinFee is the gateway's minimal bridging fee in currency units
func (tc *TestTempoChain) MinFee() (*big.Int, error) {
	return callGateway[*big.Int](tc, gatewayMinFeeMethod)
}

func (tc *TestTempoChain) runGatewayAdmin(command string, extraArgs ...string) error {
	pk, err := tc.admin.MarshallPrivateKey()
	if err != nil {
		return err
	}

	return RunCommand(ResolveApexBridgeBinary(), append([]string{
		bridgeAdminCommand, command,
		urlFlag, tc.jsonRPCAddr,
		keyFlag, hex.EncodeToString(pk),
		"--contract-addr", tc.gatewayAddr.String(),
	}, extraArgs...), os.Stdout)
}

// callGateway calls a gateway view method that returns a single value
func callGateway[T any](tc *TestTempoChain, method *abi.Method, args ...interface{}) (T, error) {
	var zero T

	rpc, err := tc.JSONRPC()
	if err != nil {
		return zero, err
	}

	input, err := method.Encode(args)
	if err != nil {
		return zero, err
	}

	gateway := tc.gatewayAddr

	outHex, err := rpc.Call(&jsonrpc.CallMsg{To: &gateway, Data: input}, jsonrpc.LatestBlockNumber, nil)
	if err != nil {
		return zero, err
	}

	out, err := hex.DecodeString(strings.TrimPrefix(outHex, "0x"))
	if err != nil {
		return zero, err
	}

	decoded, err := method.Decode(out)
	if err != nil {
		return zero, err
	}

	value, ok := decoded["0"].(T)
	if !ok {
		return zero, fmt.Errorf("unexpected %s output: %v", method.Name, decoded)
	}

	return value, nil
}

// SetCurrencyTransferPolicy sets the TIP-403 transfer policy of a currency token the test created
func (tc *TestTempoChain) SetCurrencyTransferPolicy(policyID uint64) error {
	if !tc.config.CreateCurrencyToken {
		return errors.New("the currency is pathUSD, whose transfer policy the test does not control")
	}

	return tc.policies.SetTransferPolicy(tc.admin, tc.currencyToken, policyID)
}

// DirectBridgingRequest calls Gateway.withdraw without the checks of sendtx, so the request can be
// one the oracles reject. Amounts and fees are in currency units; the gateway pulls the currency
// with transferFrom, so the sender approves it first.
func (tc *TestTempoChain) DirectBridgingRequest(
	sender *crypto.ECDSAKey, dstChainID uint8, receivers []GatewayReceiver, fee, operationFee *big.Int,
) (string, error) {
	total := new(big.Int).Add(fee, operationFee)
	for _, receiver := range receivers {
		total.Add(total, receiver.Amount)
	}

	if err := tc.policies.Approve(sender, tc.currencyToken, tc.gatewayAddr, total); err != nil {
		return "", err
	}

	return tc.policies.Send(sender, tc.gatewayAddr, gatewayWithdrawMethod,
		[]interface{}{dstChainID, receivers, fee, operationFee})
}

// GatewayReceiver is a receiver of Gateway.withdraw
type GatewayReceiver struct {
	Receiver string   `abi:"receiver"`
	Amount   *big.Int `abi:"amount"`
	TokenID  uint16   `abi:"tokenId"`
}

// AdminKey is the key that deployed the gateway; it is funded with every local stablecoin
func (tc *TestTempoChain) AdminKey() *crypto.ECDSAKey {
	return tc.admin
}

// RPCURL is the JSON-RPC address of the local Tempo node
func (tc *TestTempoChain) RPCURL() string {
	return tc.jsonRPCAddr
}

// RegisterGatewayToken registers a lock/unlock token on the gateway
func (tc *TestTempoChain) RegisterGatewayToken(
	chainIDsConfig string, token types.Address, tokenID uint16, name, symbol string,
) error {
	pk, err := tc.admin.MarshallPrivateKey()
	if err != nil {
		return err
	}

	return RunCommand(ResolveApexBridgeBinary(), tc.registerGatewayTokenArgs(chainIDsConfig, pk, token,
		EVMTokenInfo{ID: tokenID, Name: name, Symbol: symbol}), os.Stdout)
}

var (
	isReceiverAllowedMethod = abi.MustNewMethod(
		"function isReceiverAllowed(uint16 tokenId, address receiver) view returns (bool)")
	gatewayPausedMethod   = abi.MustNewMethod("function paused() view returns (bool)")
	gatewayMinFeeMethod   = abi.MustNewMethod("function minFee() view returns (uint256)")
	gatewayWithdrawMethod = abi.MustNewMethod("function withdraw(uint8 destinationChainId, " +
		"(string receiver, uint256 amount, uint16 tokenId)[] receivers, uint256 fee, uint256 operationFee)")
)
